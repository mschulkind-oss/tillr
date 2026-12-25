---
title: "Roadmap - tillr"
status: accepted
tags: [roadmap, tillr, drain, gate, observatory]
summary: "The unfinished work on tillr, ordered across ten themed milestones."
---

# Roadmap - tillr

> **Delivered copy.** This is `docs/roadmap.md` from this repository at commit `dc1fe5039f` (2026-12-25), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/roadmap.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Priority review:** 2026-12-24. Finish Ticket Zero first, then establish the drain’s state and verification contracts before expanding consumer workflows, reducing verification cost, and evolving the platform.

This page holds unfinished work and its order. Each linked design owns its own state, next step
and questions; work with no design has its only home here, with its outcome, reason and
dependencies written under the entry. What is built is described by the references under
[`docs/reference/`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/) and by each module's README, and what changed is in Git history.

Three words recur. A **seat** is a role in an item's workflow (design, build, review), which the
backend policy maps to a model. The **drain** is the loop that plans, runs, gates and lands queued
items ([`tools/tillr-drain`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/)). The **gate** is the set of checks a change
passes before and after it lands ([`tools/tillr-gate`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-gate/)).

## Ordering basis

The first rule that separates two entries decides. For reliability defects, use the
[campaign repair order](https://github.com/mschulkind-oss/tillr/blob/main/docs/archive/reliability-roadmap-audit.md) before document order.
The campaign cases in the [Wave 2 index](#wave-2-consumer-reliability--bug-index) identify the tests to run, not additional tickets.
A row can contain both a defect and a feature. Only the defect inherits the case priority.

1. **A decision only the owner can make comes before the work it blocks**, because nobody else can
   make it. The decisions are collected under
   [Open decisions that block entries](#open-decisions-that-block-entries).
2. **A defect that stops the running loop, or leaves the trunk red, outranks any build.**
3. **A substrate outranks what sits on it.** A clone that cannot build or test is the lowest
   substrate there is, so that work is first.
4. **Ties break toward the smaller change.**

## Milestone 1 — Finish Ticket Zero

**Value delivered:** One admitted ticket can reach verified closeout from a clean clone without operator rescue. **Why here:** Four contracts shipped on 2026-12-24; only `TILLR-86` is still open. **Exit cutoff:** Land and verify `tsp1`–`tsp3`: `[storage]`, Tier 2 spillover, run-log placement, and bounded settled-worktree garbage collection.

<a id="milestone-1--ticket-zero"></a>

1. **TILLR-39: ownership holds across two full clones. Shipped** (`88e91058`). An integration test runs two independent clones that share a scope-lock directory. Disjoint ownership coexists, and overlapping claims are refused before work starts.
2. **TILLR-443: declared probes resume access obstacles. Shipped** (`e5823cbe`). A worker's access obstacle that matches a repository-declared probe waits on that probe and resumes when it passes. Conditions that a worker proposes itself are [later backlog work](#later-reliability-backlog-active-consumer-bugs-and-unattended-drain-polish).
3. **TILLR-429: one forward-progress clock. Shipped in tillr** (`e69760f8`). `tillr-run` and `tillr-view` share a four-field clock that only real model and tool events advance.
4. **TILLR-445: readable IDs and titles first. Shipped** (`516004f5`). New requests and split parts get plain-word IDs, and queue views lead with titles. Existing IDs still work.
5. [**TILLR-86: finish the tiered storage and cleanup contract**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc.md). **Open, and last.** Land the remaining `[storage]` placement, Tier-1-to-Tier-2 spillover, telemetry and run-log routing, and bounded settled-worktree retention.

10. [Tiered scratch placement, Tier-1-to-2 spillover config, and settled lane worktree GC](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc.md)
    ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc-plan.md)): adds `.tillr.toml`
    `[storage]` (`scratch_dir`, `ephemeral_dir`) in `tools/tillr/settings`, wires `env > [storage] >
    default` precedence and one-way `Tier 1 -> Tier 2` spillover (`max(25%, 2 GiB)`) into
    `tools/tillr-gate` and `tools/tillr-drain`, and places `telemetry.db` and run logs (`LoopDir`)
    under `<tier2-root>/<repo-scope>/` when configured (keeping `.tillr/` defaults when
    unset), and updates `dirgc` to prune clean settled terminal lane git worktrees inside
    `RetainAge` and run `git worktree prune` on every non-dry-run pass (`tsp1`–`tsp3`, zero
    open-question waits under designer's decisions
    [`D-TSP1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc.md#D-TSP1)–[`D-TSP5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc.md#D-TSP5)).

### Related scratch and clone work

- [Evict largest idle lane scratch and worktree dirs when worktree disk budget overshoots](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/worktree-budget-largest-eviction.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/worktree-budget-largest-eviction-plan.md)): sorts Phase 3 over-budget
  idle worktree/scratch candidates largest-first (with LRU tie-breaking), discovers ended
  collectable scratch under settled `lane_closing-*` and other non-item-row lanes, prevents
  double-counted byte subtraction with a bounded re-measure continuation pass so overshoots clear
  in a single pass, and tracks `preservedLanes` plus non-pool stage locks so preserved, locked,
  and active-run worktrees and scratch stay untouched (`wbe1`, zero open-question waits).

32. [RAM-backed workspace scratch, with usage measured and bounded](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md):
    built and graduated to reference. Bounds each check and run to private RAM-backed scratch,
    compiles one stripped test binary per sharded Go package, disables Node's ephemeral compile
    cache, stops leaking notify `.sock.lock` files, moves ephemeral check and suite scratch off
    workspace btrfs with bounded failure-artifact preservation, and watches ten-lane scratch
    occupancy against a `2 GiB` ceiling on
    `drain.tmp-usage` (`123f510c`, `2e3c666b`, `70c72ed2`, `1a172b7f`, `de8990ce`, `aab7689f`,
    `a247b891`, `cd69eafc`, `9a010977`; [`OQ-WT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md#OQ-WT1)
    and [`OQ-WT2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md#OQ-WT2) settled on Option A under the
    open-question gate; enabling `ephemeral_storage = "tmpfs"` waits on the separate repository's
    `yolo-jail.toml`).

### 1. A clone that builds and tests

Every other milestone starts from a clone that can build and run its tests.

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
     - [`detached_gate_restart_test.go`](../tillr-drain/drain/detached_gate_restart_test.go)
       races its gate fixture for a process-id file.
     - `TestLandingRollWithFailedStoreMigrationAlarmsAndKeepsOldBuild` in
       [`restart_lost_worker_test.go`](../tillr-drain/drain/restart_lost_worker_test.go)
       failed once on 2026-11-24 with `database is locked (5) (SQLITE_BUSY)` in its
       `store_event` case while other suites ran beside it, and passed four times run alone
       (`go test ./drain -run TestLandingRollWithFailedStoreMigration -count=4`).
   - **Recovery reference:** [Drain suite trunk recovery](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/drain-suite-trunk-recovery.md)
     documents the hermetic test bundle, lock-safe resets, synchronous cold index loading, and
     proof-diagnostic invariants established by the ten-task recovery from `e3335506f272`.
   - **Depends on:** nothing.

### Additional reliability and consumer work

1. **Bound `.tillr/` directory growth.** Enforce hard size bounds and retention cleanup across `.tillr/` artifacts beyond largest-first idle worktree eviction so multi-gigabyte directories cannot accumulate in consumer repositories.

2. **Spill detached heavy-proof checkouts out of `/tmp` tmpfs when space is tight.** Check `statfs` free space or repo size in `detachedpool`, spill heavy-proof worktrees out of `/tmp/tillr-ephemeral` to disk-backed `.tillr/` storage when `/tmp` is constrained, and clean up stale ephemeral directories on startup. *(high priority)*

#### Reliability campaign cases (Milestone 1)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **Drain shutdown 99% CPU spin in lane scratch sweep** | **High / P1** (runaway shutdown CPU) | `tools/tillr-drain/drain/` (lane scratch sweep) | Exit the lane scratch sweep loop cleanly on `context.Canceled` / `SIGTERM` instead of spinning at 99% CPU after `stop`. | `R10` |
| **Prune landed/orphan worktrees, count dep dirs in disk budget & route compile caches** | **High / P1** (`triaged`) | `tools/tillr-drain/internal/worktreebudget/`, `tools/tillr-drain/drain/`, `tools/tillr-run/run/` | `6ffcfc969` counts `target/`, `node_modules/`, `.venv/`, and `scratch/` in worktree disk budgets by default, sweeps unindexed orphan dirs and terminal `scratch/` at startup, and allowlists `CARGO_TARGET_DIR` and `SCCACHE_DIR` in confined lanes. Remaining work: steady-state collection when `refs/tillr/green` lags, faulted-pin eviction, and `/warm` cache routing with `yolo-jail` and consumer repos. | `H6`, `R5` |

#### Consumer feature follow-ups (Milestone 1)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Tiered scratch placement & worktree GC** | High (`in_progress`) | [Tiered scratch placement & worktree GC](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc.md) ([plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc-plan.md)) | Core `TILLR_SCRATCH_DIR` Tier-2 placement and spillover are landed, as is `tillr-store compact --telemetry` / `--telemetry-only`. Remaining work is final routing of `telemetry.db` and run logs, `[storage]` placement defaults, and settled-worktree retention and GC on Tier-2 scratch. |

#### Longer-horizon follow-ups (Milestone 1)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Reflink-seed lane worktrees and untracked dependency trees on XFS/btrfs** | Normal (`triaged`) | `tools/tillr-drain/` | Use `FICLONE` / `--reflink=auto` to seed per-item worktrees and optional untracked dependency trees (`node_modules/`, `target/`, `.venv/`) from a clean base when supported. |

## Milestone 2 — Statemap Law, Closed `needs-owner` Contract & 5-Whys Ratchet

**Value delivered:** Every queue state has a defined way forward, and only the owner’s decisions reach the owner. **Why here:** Recovery and reporting need to use the same state contract. **Exit cutoff:** Upgrade `statemap --liveness` with an automatic-only reverse graph and typed roles; close all nine loopholes across `hold-lifecycle.sm`, `run-recovery.sm`, and `heavy-proof.sm`; enforce a small closed `needs-owner` allowlist backed by verified evidence rows; unify `holdrules.go` on `ready · waiting · deferred · needs-owner · faulted`; and turn the 24-hour Three-Legged 5-Whys findings into structural regression guards.

### Statemap migration and projection follow-ups

<a id="milestone-statemap-core-drain-migrations"></a>

Ordered immediately after `sm7` in [tillr state machines](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-state-machines.md)
([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-state-machines-plan.md)): once SQLite state-machine triggers and
adjudication are active, migrate the core drain transition routers onto
[`statemap`](reference/statemap.md) so behavioral
routing is statically verified and compile-time checked instead of living in hand-rolled Go
switches.

1. **Migrate `lane-lease.sm`, `hold-lifecycle.sm`, and `candidate-landing.sm` onto `tools/statemap` (landed):**
   declare each machine as a `.sm` specification under [`tools/tillr-drain/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/),
   generate compile-time-checked Go `Handlers` interfaces and exhaustive `Step()` routers with
   [`tools/statemap`](https://github.com/mschulkind-oss/tillr/blob/main/tools/statemap/), export drift-checked Markdown and Mermaid transition
   tables, and retire the corresponding hand-rolled `if`/`switch` chains.

2. **Operational routers landed.** Heavy proof, watch episodes and rolling moved to generated routers in `70f4035f1`, `d2e8c89f5` and `0ce661782`. The alert-triage pilot brings the total to seven operational specifications.

3. **Eight store specifications landed.** Commits `6d92623e4` and `3690a44c1` cover candidate, landing, trunk proof, backend closure, hold, lane, run and the default item machine. The separate [remaining-migrations brief](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-remaining-migrations.md) is also shipped; its planner, settlement, and six policy bindings now have generated route owners.

4. **Collapse dual state columns on `runs` and `lanes` onto single state-machine-backed columns:**
   unify `runs.state` / `runs.machine_state` and `lanes.state` / `lanes.retention_state` in
   [`tools/tillr-run/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-run/) onto one canonical `.sm`-backed state column per
   table, retiring the hand-written translation switch and updating all state-partition, drain, and
   observatory readers. Inventory the writers before changing the schema.

5. **Unify observatory item and node state projections onto one shared contract:**
   consolidate [`tools/tillr-view/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-view/) server-side item projections,
   terminal-state tables, node-run outcome switches, and TypeScript board state constants onto one
   canonical state contract served in the snapshot payload. Check it against the writer inventory.

7. **P4b: Finish [`statemap` liveness, bounded-retry, and lock checks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-liveness.md).** The [remaining core lifecycle migrations](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-remaining-migrations.md) are shipped. Its next layer, the [automatic way out of every fault state](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-liveness.md#8-every-fault-state-needs-an-automatic-way-out), is this milestone's typed-role check and the closing of the nine loopholes. Keep the liveness expansion and drift audit active independently of simulation and Quint, without reopening already generated route ownership.

### Tier 0: Queue, escalation, and graph correctness

The 2026-12-04 queue milestone: make sure Tier 0 actually happens - unify every conflict and hold path onto `worker -> designer -> whale -> owner` with live executable handlers, and cut `tillr-drain` over to the graph executor and fog-of-war `graphpolicy` / `graphstore` transformations so design fixups run as normal downstream graph nodes instead of `blocked` side-channels.

1. [The escalation ladder - unified operational ladder and complete state-handler map](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/escalation-ladder.md):
   landed on `main` across `ecl1` through `ecl5` (`D15`–`D19`, scripted end-to-end tests in `1ad8ed54`, with `conflict-owner` and `obstacle-owner` subsequently retired under the 2026-12-19 update to [Operating rulings §3.6](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) and tests updated in `7382f964` / `d73ae026`; companion plan retired via designer reconciliation on 2026-12-20).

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

### 5-Whys structural prevention

1. [Verify the replacement programs before `keep --restart` stops the loop](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/keep-restart-build-verification.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/keep-restart-build-verification-plan.md)): `tillr-drain keep --restart`
   already builds before it stops anything. The remaining work pins that with a failed-build test
   and corrects the documented order (`krb1`), then checks the staged programs before they are
   installed and refuses the restart when the build is interrupted (`krb2`). No open questions.

#### Reliability campaign cases (Milestone 2)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **One-command hold unblock ergonomics** | High (`triaged`) | P1 (Holds) + `tools/tillr-drain` | Provide one exact actionable command per hold class (`tillr drain unblock --item <id>` / `why --fix`) covering `lane-holds-unlanded-change`, `answered obstacles`, and `conflict-whale`; enforce the 15M token ceiling mid-run; add `--reset-attempts` and `--raise-token-ceiling` to `tillr drain retry`. | `R6`, `H1` |
| **Auto-clear `waiting_on` on answered `open-questions`, retire graduated `stage-failed` & dropped `backend-closed`** | High (`triaged`) | `tools/tillr-item/` + `tools/tillr-drain/` | Clear `waiting_on` and return `sync-design` items to `in-queue` when `open-questions` reach zero, auto-retire `stage-failed` items/alerts when source docs graduate, and auto-retire `backend-closed` alarms for backends dropped from active policy. | `H2`, `H8` |
- [**Add the Already-Resolved Evidence Scout**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/pre-dispatch-already-resolved-check.md). Gather proof that queued work is already on trunk before a lane is spent on it, starting with the wave-shaper's `already_satisfied` hints. Keep the bounded zero-LLM screen, and settle `resolved-elsewhere` only after the independent read-only closing check. An item that reaches a free slot before the scout gets to it runs normally.

## Milestone 3 — Randomized Fault-Injection DST & Transcript Review

**Value delivered:** Reproducible failures reveal lost work, stuck transitions, and dishonest status before a live drain hits them. **Why here:** Exercise the state contract from Milestone 2 before relying on individual recovery fixes. **Exit cutoff:** Build a composable fault-injection adapter on `internal/dst`, a five-bucket oracle that checks each tick, and a Markdown narrative transcript generator; run seeded random fault cohorts and audit their transcripts.

### Wave 2.5: Deterministic replay and fuzzing foundation

4. **P2.5: Replay known failures and search for omitted cases before restart.** Extend the [existing Git receipt replay](https://github.com/mschulkind-oss/tillr/blob/main/docs/archive/reliability-campaign.md#b5-shared-deterministic-simulation-and-replay) to non-Git completion, delayed delivery, cleanup during dispatch and owner holds during review. The [campaign](https://github.com/mschulkind-oss/tillr/blob/main/docs/archive/reliability-campaign.md) places shared deterministic simulation testing (DST) in B5 and input/schedule fuzzing in B6. Generate variations only after replay is stable, retain failing schedules, and check that deliberately removing a defense makes its test fail. Keep actual process and filesystem tests for behavior the simulator cannot faithfully represent.

### Broader protocol verification

<a id="wave-4-expanded-dst-quint-verification--statemap-migrations"></a>

6. **P4a: Expand replay, fuzzing and protocol verification after the campaign foundation.** Extend deterministic simulation and generated schedules across multi-lane rebase/revert/bridge/watcher interactions. The first bounded [Quint recovery model](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quint-protocols.md) belongs to the current campaign; broader protocol models, Go model-based tooling and production event-trace validation follow it. This later expansion does not defer B5/B6 or the current restart checks.

62. [Driving all of tillr with any backend through scripted fakes](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-scripted-fakes.md):
    last in this section after the landing call, seat profiles and quota profile switching
    because its offline scripted harness exercises every run adapter and profile switch end to
    end without live credentials. Core fake and scenario slices proceed while command exposure
    and gate-matrix scope wait on the owner's rulings.

## Milestone 4 — Kill Silent `faulted` States (Runtime Self-Healing & Mechanic)

**Value delivered:** The drain recovers actionable runtime failures or records a precise cause and next step. **Why here:** The state contract and fault-injection tests give these repairs a shared target and a way to prove it. **Exit cutoff:** Infra-invalid endings never spend the one-shot mechanic budget. `run-link-missing` and `command-fault` have typed dispositions and origins respectively, `format-refusal` is distinct from `boundary-scope-escape`, and `infrastructure-repeat` distinguishes missing results from stale sessions. Retain inner gate exit-4 triage logs, regenerate corrupt staged briefs, and validate `node-output-missing` in-session.

### Later reliability backlog: Core Drain Reliability

Verify these core reliability fixes in full drains.

1. **Make worker sessions continuous across the graph.** Preserve one session per seat across workflow nodes, and send only the delta on follow-up prompts so retries and handoffs do not repeat context or spend.
2. **Repair remaining lane isolation and planning refusals.** Permit the lane shim's read-only `git -c core.hooksPath=/dev/null` fixture path, run `go test ./...` without `tillr-gate`, and remove false `boundary-scope-escape` decisions from `conflict-answer`.
3. **Escalate the builder model after repeated verification refusals.** After two consecutive `verify-not-done` judge refusals, route the next build to the stronger configured model instead of repeating the same attempt tier.
4. **Keep the trunk green without bisection.** Advance `refs/tillr/green` cleanly through verified landings, and keep CI on `main` green.

### Wave 2: Consumer Reliability, Self-Healing Holds & Unblockers

1. **Campaign P0: Protect work and its evidence.** Use the [repair order](https://github.com/mschulkind-oss/tillr/blob/main/docs/archive/reliability-roadmap-audit.md) to distinguish current authority from stale evidence. Verify dispatch scope after restart, bind final receipts to the exact reviewed candidate, and protect verifiers and staged runners from premature collection. Preserve owner holds, pending reader results and unlanded work. Check the [delivery record](https://github.com/mschulkind-oss/tillr/blob/main/docs/archive/reliability-campaign.md#delivery-order-after-the-pause) before assigning a new reproduction.

2. **Campaign P1: Holds - self-heal or eliminate.** Audit every hold reason in `tillr-drain`, remove holds that do not need to exist, and make every remaining transient/infra hold self-heal automatically so full drains stop stranding items on mechanical holds:
   - Automatically requeue `run-unjudged` runs terminated by container relaunch or `SIGTERM`, automatically retry `judge-unreadable` when a `backend-window` quota alarm was active during the judge run, and exclude `judge-unreadable` and infra judge re-runs from the worker retry circuit breaker. The `test-fix-open` auto-close is **shipped**: `304e168f` and `5edd858c` close proved defects after a named test passes on newer trunk code.
   - Auto-settle completed split parents (including `claim-class-mismatch` recovery), auto-consume recorded answers on `node-answer-unread`, reserve a dedicated judge slot so finished candidates do not starve behind build lanes, and eliminate or auto-clear stale `dirty-hold`, `preserve-failed` missing-ref loops, and `conflict-answer` ping-pong holds.
   - Provide one exact actionable unblock command per remaining hold class (`tillr drain unblock --item <id>` / `why --fix`, `--reset-attempts`, `--raise-token-ceiling`, and mid-run 15M token-ceiling enforcement).

3. **Campaign P2: Consumer blockers, multi-lane built-in defaults, and drain stability.** Prioritize reproducible failures that strand work or waste quota. Keep other consumer fixes in this backlog:
   - **Faster built-in `gate-policy` defaults and onboarding:** Replace the slow multi-lane built-in defaults (`before-merge`, `lane_base: "green"`, `heavy_cadence: off`, `cap: 4`) with `landing_strategy: "after-merge"`, `auto_revert: true`, `lane_base: "tip"`, `heavy_cadence: 120m / 30 commits`, and higher gate concurrency (`cap: 6`), or emit a clear `tillr doctor` and startup warning whenever a multi-lane repository lacks `config/tillr/gate-policy.json`; lead onboarding docs with fast multi-lane setup and bulk operator commands (`tillr-view waiting`, `tillr-drain clear-fault --all-matching`); add optional `request` to `sync-plan` lineage propagation and transitive `sync-plan` child unpause when `dispatch-scope --unpause` is used on a `sync-design` parent.
   - **Core drain, gate, and shim reliability:** Eliminate idle SQLite reads, tight supervisor tickers, and drain Go GC thrash; fix AIMD `wall_cpu_stretch` false positives and SQLite WAL checkpoint starvation; fix `LoadWorkflowWith` install-root error vs. bogus `workflow-invalid`; verify `go-affected` selection for consumers, fix fail-fast `gofmt` ordering, and `(head_sha, base_sha)` memoization; replace the slow bash `git` shim with a compiled Go helper; fix `bash-shim` `DEBUG` trap in Nix wrappers and `agy` multi-line `--resume` / exit-0 `verdict.json` / idle-heartbeat stall detection; fix heavy-red attribution memoization, duplicate `fixer-main-*`, junk shell-plumbing `defect-*`, dead-keeper PID liveness, NFF push classification, Principle-Zero promotion/scope fixes, `conflict.json` staging, stale-base `exit 4` rebase, `tillr-view statusline` startup latency, and `tillr-watch` operator-session alignment.

### Runtime recovery and mechanic

34. [Every fallback in the drain, the run adapters and the gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-fallback-inventory.md):
    each path that runs because the intended one failed is removed with a loud failure, or kept
    on the owner's acceptance. Behind its eight questions.

35. [The judge and the item lifecycle](reference/tillr-judge-and-lifecycle.md): built and
    graduated to reference (automatic escalation on tested `seat` obstacles removed in `3ec96100`
    under [`OQ-JL5`](reference/tillr-judge-and-lifecycle.md#OQ-JL5); `delivery` obstacle built
    in `0b93367d` and `9725b59f`).

37. [The mechanic seat and automatic threshold escalation](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-mechanic-escalation.md):
    after the escalation ladder and operator decisions inside tillr because it fits the dedicated
    mechanic seat and threshold chain onto them, and ahead of storage trials because
    non-converging items and red trunks otherwise wait on a person. Core slices proceed while
    queue-reorder, revert-scope and profile rulings hold the rest.

22. [Preventative command shims and run boundaries for workers](reference/tillr-lane-shims.md):
    a worker is stopped before it kills another lane's process, moves a shared ref or runs a
    whole module suite, not after.

- [Route non-build seat worker obstacles through `routeObstacle`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/non-build-seat-obstacle-routing.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/non-build-seat-obstacle-routing-plan.md)): removes the build-only seat
  check (`d.Seat == "" || d.Seat == "build"`) from `workerContract` in
  `tools/tillr-drain/drain/obstacle_route.go` so non-build seat workers (`seat: design`, `edit`,
  `plan`, etc.) on regular items (`BlockConflict == nil`, `Backend != "command"`, non-comment
  items) route complete `OBSTACLE: trunk` (and `delivery` / `tooling`) reports through
  `Loop.routeObstacle` instead of falling through to `Loop.reportedBlock` and misrouting into a
  `waiting_on: "design"` conflict (`nbor1`, zero open-question waits).

- [Exempt `agy` run reports from `usage-extract` `cost usd` alarms](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/agy-usage-extract-unknown-cost.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/agy-usage-extract-unknown-cost-plan.md)): teaches `inspectReportSideDuties`
  and `recordRunSideDuties` in [`tools/tillr-run/run/side_duty.go`](../tillr-run/run/side_duty.go)
  (and `Exec` in [`tools/tillr-run/run/exec.go`](../tillr-run/run/exec.go)) to accept
  `cost usd: unknown` on `agy` runs (`agy`, `agy-*` policy backends, and runners backed by
  `run-agy`) and clear latched `usage-extract` alarms when token usage is present, while keeping
  `tokens` checks on `agy` and `cost usd` checks on USD-reporting backends (`aue1`, zero
  open-question waits).

- [Add safe recovery guidance to trunk rewrite holds](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-rewrite-hold-guidance.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-rewrite-hold-guidance-plan.md)): a `trunk-rewritten` hold says that it
  also stops the next workflow step of started items, and gives three conditional recovery routes
  with the lost tip filled in. When the hold does not record which branch moved, its text stays
  neutral and offers no trunk command. `tillr drain why` comes first (`trhg1`), then `tillr-view`
  (`trhg2`). No hold or ancestry check changes, and nothing runs automatically (Flapboard
  `TILLR-496`, no open questions).

### Additional reliability and consumer work

1. **Eliminate mechanical hold stranding across full drains.** Auto-heal stale `dirty-hold`, `preserve-failed` missing-ref loops, and `node-answer-unread` holds so full drains stop stranding ready items on mechanical states.

2. **Handle provider quota failover and probe authentication.** Add clear authentication guidance to failed backend probes ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/failed-backend-probe-auth-guidance.md), [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/failed-backend-probe-auth-guidance-plan.md)) covering managed-settings probe auth (`bpa1`), alongside automatic weekly-quota failover on `claude-build`.

3. **Fix `run.ending-call-failed` schema rejections.** Reduce ending-call schema and offer rejections on live runs.

4. **Preserve check-node candidates and align closing-check briefs.** Keep committed `conflict-answer` candidates when `check` exits on a missing report, emit all ten required closing-check brief sections, and permit empty `findings` arrays on passing split verdicts.

5. **Record refusals on failed `command` nodes without a `fail` edge instead of holding `run-link-missing`.** When a `command` node exits 1 (`stated_ending={cause:fail, source:command}`) on non-`work-then-judge` workflows (such as `plan-work-verify@v1`) with no `WhenOutcome: "fail"` edge, `tools/tillr-drain/drain/workflow.go` (`failedCommand`) skips `l.refuse` and calls `l.abandonFromBase`, leaving a terminal `failed` run with no refusal or landing that the planner holds as `run-link-missing`. Record a refusal or `node-failed` hold directly so the failure cause stays visible.

6. **Stop `agy` `stream.err` idle notices from resetting `--max-idle-timeout` and avoid `side-duty-failed` alarms on `timed-out` buffered-envelope runs.** Ensure `root agent idle; waiting up to ...` lines in `stream.err` do not reset `streamFreshnessOnly` in `tools/tillr-run/run/exec.go`, and suppress or auto-clear `spend-extract`, `stream-parse`, and `usage-extract` `side-duty-failed` alarms when a `timed-out` buffered-envelope run has an empty `stream.log`.

7. **Surface failing/timed-out check IDs and SIGTERM cause in `drain.heavy-fault` and preserve per-attempt rolling logs.** Replace the generic `"heavy proof ended unknown without a verdict"` message with the actual timed-out/failing check IDs and exit/signal cause, and keep `.tillr/items/.rolling/logs/` files per attempt instead of overwriting or dropping attempt-1 logs on retry.

8. **Extract `FATAL ERROR:` / OOM summary lines before tailing stderr in `drain.infrastructure-failure` and `drain.backend-outcome`.** Preserve V8/runtime fatal OOM lines instead of truncating to the last 5 stack-frame lines.

#### Reliability campaign cases (Milestone 4)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **Evaluator `ENOENT` crash-loop on GC-pruned producer `session-id`** | **Critical / P0** (crashes drain loop) | `tools/tillr-drain/drain/` (`workflow_evaluator.go`) + GC retention | Guard missing `session-id` files when evaluating reused producers so `tillr-drain loop` never crash-loops on `ENOENT`, and retain live producer session artifacts across GC passes until downstream consumers settle. | `R1` |
| **`node-answer-unread` vs. `tillr-drain retry` deadlock** | **Critical / P0** (unrecoverable item deadlock) | `tools/tillr-drain/drain/` (`retry` & conflict handling) | Allow `tillr-drain retry` (and next-tick auto-consumption) to break deadlocked `node-answer-unread` holds when a conflict is raised instead of refusing with `"conflict is raised; the loop moves"`. | `R2` |
| **Weekly quota stall failover, berth release & `unknown field evidence` judge holds** | **High / P1** (zero-throughput quota stalls) | `tools/tillr-drain/drain/` + `tools/tillr-drain/internal/reviewcheck/` | Release or exclude quota-paused lane berths so healthy seats are not starved during weekly quota windows, support policy-configured failover where authorized, and tolerate unknown `evidence` fields in judge verdicts instead of holding as `judge-unreadable`. | `R3`, `H3` |
| **Stop junk auto-defects from shell plumbing** - **shipped** | High (`triaged`) | `tools/tillr-drain/drain/` (auto-defect filing) | Junk shell and git plumbing obstacles no longer create defects. The implementation is at `4e943da9`; retain a regression for bulk dismissal and tooling-defect release. | `H7` |
| **Generated defect dedupe on normalized tool path, and whole-suite-blocked defects** | High (`triaged`) | `tools/tillr-drain/drain/defect.go` + `tools/tillr-drain/internal/triage/` + `tools/tillr-run/shims/lib/go.sh` | Key generated `defect-*` identity on the tool path, not the raw command with SHAs or notes, so a repeated report attaches to the open defect; give a defect blocked by the `go/whole-suite` shim a scoped grant or a non-looping hold instead of a `conflict-whale` dead end in repos without `tools/tillr-gate`. | `H9` |
| **Accept exit-0 `agy` judge `verdict.json` when `RESULT: done` is omitted** - **shipped** | High (`triaged`) | `tools/tillr-run/extract/` + `tools/tillr-drain/internal/postgatereview/` | Valid exit-0 `agy` judge and post-gate `verdict.json` envelopes with `status: SUCCESS` are accepted at `225637b6` even when `RESULT: done` is omitted. | `H3` |
| **Cross-slot Pi relocation and unread/report-missing recovery** - **shipped** | High (`triaged`) | `tools/tillr-run/backends/pi/` + `tools/tillr-drain/drain/` | Cross-slot Pi session relocation and fresh-start `unread_report_restart` recovery are shipped at `61bf200d` and `1b7d6671`; `176e3c18` holds `report-missing` and gate refusals by their recorded step and auto-returns them. | `H4` |
| **Plan-judge empty `task` on `coverage` & landing `"criterion-not-met"` category** | **High / P1** (rejects valid judge objections) | `tools/tillr-drain/internal/reviewcheck/` | Allow empty `task` on `CheckCoverage` findings in `ValidatePlan` when `section` and `why` are provided, and accept `"criterion-not-met"` (plus `"criterion"`) in `landingCategories` and list it explicitly in the landing-review judge brief so valid unmet-criterion objections do not hold as `judge-unreadable`. | `H3` |
| **Exclude `judge-unreadable`/infra retries from breaker & stop `conflict-answer` ping-pong** | High (`triaged`) | `tools/tillr-drain/internal/runhistory/` + `tools/tillr-drain/drain/` | Exclude `judge-unreadable` / infra judge re-runs from the worker retry circuit breaker's attempt and 15M token ceilings, and record `blocked_by` or trip the breaker on repeated `conflict-answer` -> `build` `RESULT: blocked` loops. | `R9`, `H1` |
| **Multi-line JSONL `AgyDialect` `--resume` parsing & `agy` idle-heartbeat stall detection** | High (`triaged`) | `tools/tillr-run/` + `tools/tillr-watch/` | Parse multi-line JSONL envelopes appended by `agy --resume` in `AgyDialect`, and track `proc-exec.jsonl` / stream freshness with a configurable max-idle timeout and stall alert. | `H4` |
| **`conflict-answer@v1` stale `plan-task-invalid` fence refusal** | High (`triaged`) | `tools/tillr-drain/` | Fix `conflict-answer@v1` `check` node evaluating a stale tree/ref for `plan-task-invalid` and rejecting valid `conflict-answer` runs on path fence. | `R9` |
| **`preserve-failed` missing-ref refault loop** | High (`triaged`) | `tools/tillr-drain/` | Stop `preserve-failed` from re-faulting 4s after `clear-fault` when `refs/tillr/preserved/*` is missing without a retention record (extends `6ba6b94ca`). | `R5` |
| **Finding-level `compliance-repeat` keying & atomic `tillr-drain retry`** | **Normal / P2** (false owner holds & two-step unblock) | `tools/tillr-drain/drain/` | Key `compliance-repeat` on the specific finding or term rather than the bare rule ID so genuine forward progress never escalates to `waiting_on=owner`, accept the parent worker run ID in `tillr-drain retry` when a child post-gate judge run holds the item, and clear `waiting_on=owner` atomically during `retry`. | `H1` |
| **`worktree-registry.lock` timeouts, obstacle-hook exit 128 & `pi-scout` empty final turn** | **Normal / P2** (transient stage/hook/scout holds) | `tools/tillr-drain/drain/` + `tools/tillr-run/` | Reduce `worktree-registry.lock` contention during staging (including cold-starting 10 lanes on large repos where 30s timeouts crash the loop with `exit 4` during `run boundary before:` and leave a stale `tillr-land` lock), fix auto-defect `tooling-works` `cannot-judge` holds, fix AGY `side-duty-failed` (`spend-extract`, `stream-parse`, `usage-extract`), and handle empty final assistant turns on `pi-scout`. The `mcp__tillr__obstacle` exit-128 no-HEAD and `classify` no-decision defect is **shipped** at `fd717439`. | `H4` |
| **`agy` idle-timeout drain wiring & `compaction-scout` exit-2 backoff** | **High / P1** (`triaged`) | `tools/tillr-drain/drain/` + `tools/tillr-run/` + `tools/tillr-drain/internal/contextdag/` | Wire `MaxIdleTimeout` from `tillr-drain` into `tillr-run` for `agy` buffered runs so idle background tasks cannot hang for the full `--print-timeout` wall and emit unparseable empty envelopes, and add failure backoff or opt-out for `compaction-scout` (`brief-kind: bespoke` preflight fix shipped on `main`). | `H3`, `H4` |
| **`git-lean` `work-then-judge@v1` judge `CHANGES REQUESTED` vs. `RESULT: done` contradiction** | **High / P1** (`triaged`) | `tools/tillr-drain/drain/` + `tools/tillr-run/` | Enforce a stricter judge footer/verdict contract in `work-then-judge@v1` / `tillr-run` or detect `CHANGES REQUESTED` contradicting `RESULT: done` so rejected candidates route back to `work` with blockers instead of being recorded as `submitted` and forwarded to `tillr-loop gate`. | `H3` |
| **Passing-judge `run-link-missing` & `settle-failed` vs. `waiting_on` reconciliation** | **High / P1** (`triaged`) | `tools/tillr-drain/internal/planner/plan.go`, `tools/tillr-drain/drain/why.go` | `64312a64e` surfaces concrete `run_id`, `state`/`end_cause`, and `--acknowledge unjudged` retry command in `tillr drain why` for `run-unjudged` holds. Remaining work: investigate/fix passing `judge` runs (`stated_ending: submitted`) falling through `mayBeARetry` into `run-link-missing`, and reconcile `settle-failed` vs. `waiting_on: design` projection between `why` and `item show`. | `R4`, `H1` |

#### Longer-horizon follow-ups (Milestone 4)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Charter-configurable plain boundary excludes, atomic `drain-*.json` writes & `LEFT-UNDONE` details** | Normal (`triaged`) | `tools/tillr-drain/` + `tools/tillr-view/` | Support charter-configured excludes and byte limits in `TakePlainBoundary`, write `.tillr/loop/drain-*.json` atomically (and tolerate 0-byte files in `tillr-view`), and surface `LEFT-UNDONE` criterion/artifact details instead of generic `node-output-missing`. |
| **Land-call `left_undone` quote mismatch on split parts** | Normal (`triaged`) | `tools/tillr-drain/drain/` | Decide how a paraphrased `left_undone[].quote` on a land call is refused: one re-prompt with the saved request words, or a retryable worker refusal, instead of a zero-retry `node-output-missing` hold. Also decide whether split-part briefs tell workers not to list sibling parts in `left_undone`. Filed as `item-request-08fc53bbbb`. |

## Milestone 5 — Honest 5-Bucket Footer, Status & Alert Hygiene

**Value delivered:** Operators see which work can move, which work is blocked, and whether an alert still needs attention. **Why here:** The displays must reflect the state and failure facts established in Milestones 2–4. **Exit cutoff:** Render capacity as `6/10 lanes · 0/2 express` instead of `ord`/`exp`. Replace `held` with `ready · waiting · deferred · needs-owner · faulted` in `queue_disposition`, including retained candidates, and align `why`, status and the footer. Deduplicate and auto-reconcile `whale-escalation` alerts; distinguish stale quota telemetry from backend closure.

### 8. Watching and alerts

Eighth: these report what sections 3 and 4 repair.

- Fix `fast-gate-median-slow` in
  [`tools/tillr-watch/rules/fast-gate-slow.toml`](../tillr-watch/rules/fast-gate-slow.toml)
  to gate on load-invariant CPU time / per-check `budget_ms` rather than raw `wall_ms` (which
  false-positives under concurrent lanes in consumer repos), and clarify consumer-repo triage
  routing when a core watch rule fires.
- Fix `watch.alert.escalated` `remedy_command` in
  [`tools/tillr-drain/internal/alertroute/auto_item.go`](../tillr-drain/internal/alertroute/auto_item.go)
  (currently suggests `tillr watch show <id>`, which fails with `unknown face "show"`) so it
  either routes to a valid `tillr watch` command or implements `tillr-watch show`.

- [Alert episode deduplication, item-linked quiet periods, and reminder lifecycle](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md):
  built on `main` across all four slices - `B1` episode deduplication (`69e749ef`), `B2`
  fix-linked quiet periods (`91f14b0b`), `B3` resolved-history wake suppression and batched
  reminders (`1b914bca`), and `B4` auto-settlement and queue routing of resolved alerts
  (`654675cb`) - with [`OQ-TWAF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1)
  and [`OQ-TWAF2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF2)
  settled, and graduated to `CURRENT`.

63. [The alert triage seat](reference/tillr-alert-triage-seat.md): built; triage runs in a seat
    inside tillr on top of [the alert workflow](reference/tillr-watch-alert-workflow.md).

- **[Add `--outcome no-change` to `tillr watch settle`](reference/tillr-watch-alert-workflow.md#16-no-change-settlement):**
  built on `main` (`9bf4e592`, hardened in `282b0a25`) and graduated to `CURRENT` inside
  [the alert workflow reference](reference/tillr-watch-alert-workflow.md). Amends
  [`R-AW1`](reference/tillr-watch-alert-workflow.md#R-AW1)
  ([`D-TW64`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW64)) per the 2026-12-07 owner ruling (under designer's
  decisions [`D-WSNC1`](reference/tillr-watch-alert-workflow.md#D-WSNC1)–[`D-WSNC5`](reference/tillr-watch-alert-workflow.md#D-WSNC5),
  which the owner may overturn) to allow settling investigated alerts with `--outcome no-change`
  without `--item` when `--by`, `--cause`, and `--evidence` are all non-empty (`wsnc1`).

- [Exclude post-gate review objections from `drain-repeated-item-conflicts`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/watch-exclude-post-gate-conflicts.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/watch-exclude-post-gate-conflicts-plan.md)): amends
  [`D-TW51`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md#D-TW51)
  ([`D-TW-RIC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1))
  backward-only so routine post-gate review objections (`event.conflict_id matches "^post-gate-"`
  with `event.waiting_on == "design"`, staged by `stagePostGateDesignerRepair`) are excluded from
  `drain-repeated-item-conflicts` and do not combine with a single worker obstacle to trigger a
  false alert (`wpg1`, zero open-question waits).

- [Exempt `sync-design` parents resolved by their own child slices from `drain-resolved-elsewhere-after-run`](reference/watch-exempt-sync-design-resolved-elsewhere.md):
  built on `main` (`9bf4e592`, graduated to `CURRENT`); exposes `item.intake_source` through the source-neutral
  `items` watch projection and narrows `drain-resolved-elsewhere-after-run.toml` so normal
  `tillr-item/sync` `doc:` stage completions of `sync-design` parent items do not fire
  false-positive warnings while genuine wasted-run `resolved-elsewhere` alerts remain active
  (`resd1`).

- [Exempt completed split parents from `drain-resolved-elsewhere-after-run`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/resolved-elsewhere-split-parent.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/resolved-elsewhere-split-parent-plan.md)): exposes boolean
  `item.split_parts_landed` on the `items` watch projection across `watch.ItemRow`,
  `TillrStoreSource`, `checkProjectionOperands`, `lintRuleExpr`, and all `ItemTableReader`
  implementations, and adds `and not item.split_parts_landed` to
  `drain-resolved-elsewhere-after-run.toml` so completed split parents whose required split parts
  all landed do not fire false-positive warnings when closed as `resolved-elsewhere` while
  incomplete split parents and ordinary items still alert (`t1`, zero open-question waits).

- [External-fix settlement behavior across new-instance reopens](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/external-fix-reopen.md):
  draft design raising [`OQ-TWEFR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/external-fix-reopen.md#OQ-TWEFR1) on
  whether `--outcome external-fix` keeps single-instance reopen under
  [`R-AW4`](reference/tillr-watch-alert-workflow.md#R-AW4)/[`R-AW5`](reference/tillr-watch-alert-workflow.md#R-AW5)/[`OQ-AW1`](reference/tillr-watch-alert-workflow.md#OQ-AW1),
  adds a bounded `--until` window, or keeps watch reopening intact while suppressing only
  autonomous LLM triage re-dispatch.

- [Monitor `/tmp` and workspace disk headroom and raise immediate ENOSPC watch alerts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/disk-headroom-and-enospc-alerts.md)
  ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/disk-headroom-and-enospc-alerts-plan.md)): sample free space in the drain,
  show low headroom in the statusline and Observatory, wake the operator when `/tmp` runs low, and
  classify "no space left on device" in gate, heavy-proof and staging failures as an
  infrastructure fault. The alert still arrives when the full disk stops the `state.db` write
  (`dh1`–`dh4`, zero open-question waits).

64. [The watch rules not yet shipped](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md): the designed rules that have no
    file under [`config/tillr/watch/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-watch/rules/).

65. [Watching the hosted continuous-integration run of each published commit](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-hosted-ci-watch.md):
    after the alert workflow, alert triage seat and watch rules because it routes distinct
    hosted failures through them, and ahead of read-face timing, session recording and the
    general non-tillr watch because published commits that fail hosted checks otherwise go
    unwatched until a person checks the remote. Slices 1 and 2 (`s1`–`s2`) are built
    (`f8847346`, `46d640fa`); [`OQ-CI1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-hosted-ci-watch.md#OQ-CI1)–[`OQ-CI3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-hosted-ci-watch.md#OQ-CI3)
    settled under the open-question gate, unblocking Slices 3–5 (`s3`–`s5`).

- *Observatory Control Room* - promoted to [Tier 0.5](#tier-05-observatory-control-room-orthogonal-1-berth)
  above.

67. [Session recording](design/session-recording.md): slices `sr1` (`59aed743`, Claude logs and
    `run.record.json` usage) and `sr2` (`313e3e84`, JSON-safe `bash-shim.sh`) are built on `main`;
    two independent slices remain in the [companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/session-recording-plan.md)
    (`sr3` shim wiring for `run-agy` and `run-muse`, and `sr4` removing retired `slot-waits.jsonl`
    readers).

68. [A watch any agent can use without tillr](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md): lower priority
    than the drain's own work by the owner's instruction. Slices 1 through 7 are built on `HEAD`;
    the remaining three slices (`s8` to `s10`) wait on
    [`OQ-GW1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW1) to
    [`OQ-GW3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW3).

### Operational audits on `composable-audit-loops` (`tillr-audit`)

<a id="milestone-operational-audits-on-composable-audit-loops-tillr-audit"></a>

Promoted to high priority (2026-12-09) on top of the built
[composable audit and meta-loops](reference/composable-audit-loops.md)
engine because trailing 100 to 200 run
scout audits repeatedly surface the largest cost and latency wins across a live drain: wire
recurring efficiency, bug-cluster, doc-drift, `.sm`-drift, and slow-check audits onto
`tillr-audit`, `tillr-watch`, and `scheduled-tasks` (`st4`) so regressions are caught mechanically
rather than by operator memory.

1. [Periodic run-efficiency and bug-cluster audits](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/periodic-run-efficiency-and-bug-cluster-audits.md):
   adds a mechanical `tillr-watch` due-ness rule (`run-efficiency-audit-due` settling only on a
   verified `loop.cycle.closed` receipt), a bounded read-only scout loop under
   [`config/tillr/loops/`](https://github.com/mschulkind-oss/tillr/blob/main/config/tillr/loops/), autonomous execution via `scheduled-tasks`
   (`st4`), and generic target routing (`scope: "self"` to `tillr-item`; `scope: "external"` through
   a pluggable external-finding sink with zero Flapboard coupling in `tillr` core). Zero open-question
   waits ([`D-PEA1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/periodic-run-efficiency-and-bug-cluster-audits.md#D-PEA1) through
   [`D-PEA4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/periodic-run-efficiency-and-bug-cluster-audits.md#D-PEA4) settled 2026-12-10
   as designer's decisions).

2. [Scheduled tasks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scheduled-tasks.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scheduled-tasks-plan.md), remaining task `st4`, zero open-question
   waits): V1 has shipped the `due_at` / `recur_interval_ms` schedule fields and write faces,
   `not-due` admission, queue projection, and idle-wake behavior. The remaining `st4` slice adds
   in-place `landed -> in-queue` and verified `no_change` re-arm so periodic audits and goal
   monitors can run autonomously inside unattended drains when no whale is attached.

3. **Doc-drift and link/citation audit:** schedule recurring Markdown link, anchor, commit-SHA
   citation, and scratch-path checks on `tillr-audit` with mechanical evidence verification and
   deduplicated follow-up filing (`item-request-2dc0702166`).

4. **State-machine `.sm` drift and hand-rolled switch audit:** schedule recurring `statemap`
   `check` / `export --check` / `gen --check` sweeps and hand-rolled Go switch tracking across core
   drain packages on `tillr-audit`. The [migration brief](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-remaining-migrations.md)
   is shipped; keep this audit as the forward regression guard, not as a repeat of the migration.

5. **Slow-check and gate-CPU regression audit:** schedule recurring gate verdict timing and CPU
   regression scans across fast and heavy checks on `tillr-audit` so checks regressing past budget
   are linked or filed automatically (`item-request-dd5e062f0f`).

### Additional reliability and consumer work

1. **Recover watch and scout wake states.** Guard against empty final scout turns, and suppress false overdue alerts while a candidate waits for a dirty trunk.

2. **Discover `.tillr/state.db` automatically in the Pi footer after store initialization** ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/pi-footer-automatic-store-discovery.md), [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/pi-footer-automatic-store-discovery-plan.md)). Replace the early absent-store return in `yolo-packs/tillr/files/extensions/tillr-status.ts` with a three-mode lifecycle (`inactive`, `discovering`, `polling`) driven by a quiet, bounded exponential-backoff `checkExists` probe (`3s` to `15s`, unref'd `setTimeout`, zero `tillr-view` spawns and zero direct SQLite reads), handle-owned timer callbacks, generation-scoped `inFlightGen` fetch isolation, post-`await` current-session command guards, and strict teardown across `/tillr-status off`, headless sessions, `session_switch`, and `session_shutdown`, with deterministic tests in `tests/tillr-status.test.mjs` (Flapboard `TILLR-483`).

3. **Support post-landing rolling-window cooldowns or bounded `--until` silences without an open `--item` in `tillr-watch`.** Rolling-window rules such as `fast-gate-median-slow` can trigger `recurred-after-item-landed` while pre-fix `drain.fast-gate-timing` runs age out of the 20-run window, and `tillr-watch silence` currently rejects landed or empty `--item` values.

4. **Close retrospective observability and log-noise gaps.** Separate DAG node runs from retries in `tillr-view efficiency` (`runs/item`, `attempts/item`, `first_pass_clean_pct`, and 6-bucket split), fix the `--until` post-window token leak, add `--since`/`--until`/`--json` and non-zero `wall_s`/model attribution to `tillr-trace cost`, partition `fast-gate-median-slow` across `tools/gate/checks/` changes, alert on dormant post-merge heavy proof, and deduplicate `unsettled-watch-alerts` pass log spam.

### Additional reporting and audit work

1. [**Cluster repeat endings**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/periodic-run-efficiency-and-bug-cluster-audits.md). Group runs that keep ending the same way, so one cause becomes one finding instead of many alerts.

2. **Digest stranded leases and holds.** List leases with no live worker and holds that nothing is due to clear, each with its next action. Include this section in the repeat-endings report; one periodic audit owns both.

#### Reliability campaign cases (Milestone 5)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **`tillr-watch` operator-session alignment, `delegate:` nudge, `settle` fixes & quiet non-landing stderr** | High (`triaged`) | `tools/tillr-watch/` + `yolo-packs/tillr/skills/whale/` + `tools/tillr-drain/main.go` | Align `tillr-watch wait --owner whale` with `operator-session` delivery, update `whale/SKILL.md` `keep` flags, add `delegate:` nudge & `tillr-view status` hint + CI watch integration, include `--cause`/`--evidence` in notice `settle` templates, allow `global` `fix-rule` settle, suppress `no-pass` after `--exit-when-drained`, and silence skipped trunk-rule stderr on non-landing charters. | `H8` |
| **Clear `heavy-fault` alarm after green heavy proof (`phase` mismatch)** | **Normal / P2** (sticky false red alarm) | `tools/tillr-drain/alarms/` | Match `phase="ended"` alongside `phase="run"` when clearing `heavy-fault` alarms so a passing heavy proof clears the alarm reliably. | `N1` |
| **Watch & refusal-alert hygiene (`gate-verdict-overdue`, refusal concat)** | **Normal / P2** (noisy false alerts & stuck wakes) | `tools/tillr-watch/` + `tools/tillr-drain/drain/` | Pair every `gate.started` with a verdict event and recognize `drain.gated` on dirty-trunk re-examinations, and stop concatenating already-fixed findings into `drain.refusal`. | `H3`, `H8` |
| **`trunk-rewritten` visibility in `why` & operator-amend recovery UX** | **Normal / P2** (silent queue freeze on operator amends) | `tools/tillr-drain/drain/` (`why`, `accept-rewrite`, `rewrite-history`) | Surface `trunk-rewritten` holds prominently in `tillr-drain why` instead of reporting `could run now N`, default `--now` and print the `tillr-drain rewrite-history` next step when `accept-rewrite` sees differing trees, and ignore unrelated `refs/heads/recovery/pi-subagents/*` refs during `rewrite-history`. | `H5`, `H8` |
| **Alert-triage consumer-repo `triage-run-failed` gating & preflight stderr surfacing** | Normal (`triaged`) | `tools/tillr-drain/drain/alert_triage.go` + `tools/tillr-run/` | `triage-bin` PATH/subcommand wrapper fix shipped at `d4428b558`; remaining work is skipping `triage-run-failed` auto-filing in consumer repos without `tools/tillr-drain` and capturing/surfacing preflight stderr on exit 2. | `H4`, `H8` |
| **Empty heavy-tier gate program causing permanent `heavy-fault` alarm under `after-merge`** | Normal (`triaged`) | `tools/tillr-drain/heavyrun/heavy.go`, `tools/tillr/testbudgets/` | Support an explicit heavy-proof opt-out in `config/tillr/gate-policy.json` (or vacuous/fast-only handling when zero heavy-tier checks are declared) so fast-only repos do not hit permanent `heavy-fault` alarms and circuit-breaker spam. | `H5` |
| **`tillr drain why` `cost per seat` and `median cost` `unknown` on partial missing runs** | Low (`triaged`) | `tools/tillr-drain/landed_cost.go` | Aggregate known run/item costs in `cost per seat:` and `median cost, last 20 landed build items:` (reporting partial-sample exclusion) instead of collapsing the entire summary to `unknown` when an older item lacks cost data. | `N1` |
| **Fix `tillr-status` footer reporting active lanes as quiet longer than run duration** | Normal (`triaged`) | `yolo-packs/tillr/` (`tillr-status.ts`) + `tools/tillr-view/` | Ensure `tillr-status.ts` / `tillr-view running --json` clamps or derives active-lane quiet duration from the current run's start/activity timestamps so active lanes never show quiet times exceeding their elapsed runtime. | `N1` |

#### Consumer feature follow-ups (Milestone 5)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Whale check-in idle-lane reasons, queue runway & consumer reporting** | Normal (`triaged`) | `yolo-packs/tillr/skills/whale/` | Standardize idle-lane reasons, caps, queue runway, generic linked-ticket status, and fresh subagent check-in enforcement/reporting guidance in Whale check-in reports. |
| **`tillr-view` loop-dir `LOG` path, restart header, `perf-log --store` & `events --tail`** | Normal (`triaged`) | `tools/tillr-view/` | Point `LOG` to `<root>/.tillr/loop/<runID>/`, show pending restart-drain status and clear stale `loop: fault` on heartbeat, and add `--store` to `perf-log` plus `--tail`/`--limit` to `events` (role-based running capacity breakdown shipped). |
| **Opt-in `--max-weekly-pct` quota gating** | Normal (`triaged`) | `tools/tillr/` + `tools/tillr-drain/` | Add an opt-in `--max-weekly-pct <N>` quota ceiling (unset by default so interactive runs remain uncapped) wired to live Codex and AGY weekly quota exposure from `tokenbadger` and `yolo-jail`; halt new dispatches and surface a quota-pause hold once the run/window reaches the configured share. |

#### Longer-horizon follow-ups (Milestone 5)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Clear `rolling-unknown` alarm when `heavy_gate` supersedes `rolling`** | Normal (`triaged`) | `tools/tillr-drain/drain/` + `tools/tillr-drain/alarms/` | Clear or avoid latching `rolling-unknown` when `heavy_gate` (`tillr-gate`) supersedes `rolling` proofs on newer trunk commits. |
| **`tillr-status` host API stability & downstream lane-inspector ownership** | Normal (`triaged`) | `tools/tillr-view/` + `yolo-packs/tillr/` | Decide whether `tillr` owns the interactive Pi lane-inspector extension (`registerFooterHook`/`registerInspectorHook` host API) or stabilizes and documents the host extension API so downstream lane inspectors do not break on `registerRenderer` drift. |
| **Non-root `statusline` store discovery** | Normal (`triaged`) | `tools/tillr-view/` | Allow `tillr-view statusline` / footer to discover or follow active non-root drain stores (external charter bundle support has shipped). |

## Milestone 6 — Responsive Store, WAL Fencing & Fast Pass

**Value delivered:** The loop and its read commands remain responsive under load. **Why here:** The operator-facing state contract comes first so performance work can preserve the same answers. **Exit cutoff:** Fence WAL checkpoints around `closed_backend_probe.go`, fix `withPollReaderMode` starvation, use a planning `ReadTx`, and measure then address the remaining `plan` and `why` hot paths.

### Store reads and event storage

8. [Tiered storage and semantic event compaction: keeping `state.db` hot without deleting history](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md)
   (**Partly shipped:** `tillr-store compact --telemetry` and `--telemetry-only` landed at `fe881602`.):
   splits the monolithic
   `state.db` into three independent tiers (hot operational `state.db` under `50 MB`, separate
   `telemetry.db` with `5m`/`1h`/`1d` rollups, and cold `history.db` terminal item summaries plus
   compressed `.tillr/archive/` bundles), paired with content-addressed `payload_blobs`
   deduplication and a crash-safe five-phase compaction and migration pipeline
   ([`OQ-TS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS1) and
   [`OQ-TS5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS5) settled by owner rulings;
   [`OQ-TS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS2) through
   [`OQ-TS4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#OQ-TS4) settled as designer's
   decisions in the [Decision Ledger](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-storage-and-event-compaction.md#decision-ledger);
   ready for the `plan` seat).

29. [A probe for a closed backend](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-closed-backend-probe.md): one failed run stops
    closing a backend for every seat until a person probes it.

38. [Storage](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md): the usage repairs and the structure comparison are
    complete. The trials met the pre-committed stop condition in today's multi-process SQLite
    record, so the settled design stops at S2 behind `graphstore` and retires S3/S4; no writer
    process or per-item-log migration is scheduled.

66. [Read-face timing](reference/tillr-read-face-timing.md): a slow read command is measured and
    alerted on without the read writing to the store. Built on `main` across Slice 1 (`rft1`,
    `c857afb9`, single-flight sampler and `drain.read-face-timing` event) and Slice 2 (`rft2`,
    `5f868cfa`, live-baseline-calibrated `read-face-slow.toml` watch rules); graduated to `CURRENT`.

### Additional reliability and consumer work

1. **Eliminate `tillr-drain` D-state stalls.** Reduce filesystem lock waits during steady-state drain passes. The digest caching half is in [Milestone 6](#read-path-and-digest-costs). *(high priority)*

2. **Prevent SQLite WAL checkpoint starvation, worktree budget deadlocks, and keeper false stops.** Run periodic `PRAGMA wal_checkpoint(PASSIVE)` / `TRUNCATE` under drain contention, enforce hard `.tillr/` worktree budget limits without deadlocking or hiding eviction targets, and stop `tillr-keep` from exiting on transient stale lock files with bounded backoff.

3. **Reduce `tillr-drain` VFS `dentry`/`fstatat` churn and context-switch overhead (`csw/s`) under multi-lane load.**

### Read path and digest costs

1. **Make `tillr-drain why` fast.** Answer why an item is not running from facts the loop already has, without a fresh document walk. `956aba6b` removed one slow path. Measure the remaining time on a large live store before choosing the next fix.

2. **Cache `siblings.selfDigest` across processes.** `489b980c` skips needless hashing and caches the digest inside one process. Each short-lived command that needs the digest still hashes the full binary once, so measure that cost and share the result between processes if it matters.

3. [Absolute latency budgets and the slow-pass alarm](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/latency-budgets-and-slow-pass-slo.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/latency-budgets-and-slow-pass-slo-plan.md)): time planning, dispatch, keeper
   restart, the `tillr` build and focused test packages against fixed limits after merge, and alarm
   when three of the last five recorded passes are slow instead of only above `120` seconds
   (`lb1`–`lb5`, zero open-question waits). The existing growth checks cannot see a path that is slow
   at every store size, so these limits tell the rest of this milestone whether its work was enough.

#### Reliability campaign cases (Milestone 6)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **AIMD `wall_cpu_stretch` guard** | High (`triaged`) | `tools/tillr-drain/drain/` (AIMD) | Guard near-zero CPU denominators in AIMD `wall_cpu_stretch` calculation and require PSI corroboration before halving lanes (stops `495x-603x` false positives collapsing lanes 10 to 2). | `H6` |
| **Eliminate idle SQLite reads & tight tickers** | High (`triaged`) | `tools/tillr-store/` + `tools/tillr-drain/` | Gate idle SQLite reads on `PRAGMA data_version`/cursor and back off 10–50ms supervisor tickers without changing event or capacity accounting. | `H6` |
| **`tillr-view statusline` latency & `--ansi --width`** | High (`triaged`) | `tools/tillr-view/` | Eliminate 3–6s `tillr-view statusline` startup latency (lazy schema/buildstamp) and add native `--ansi --width` mode. | `N1` |
| **Cross-repo concurrent `tillr-run` PSI throttling & host lane coordination** | **High / P1** (`triaged`) | `tools/tillr-drain/internal/aimd/`, `tools/tillr-drain/drain/` | Wire existing `/proc/pressure/cpu` PSI readings into `tillr-drain` dispatch backoff when host CPU pressure or load spikes, and coordinate cross-repo lane budgets and cgroup CPU weights with `yolo-jail`. | `H6` |
| **Fix `tillr-watch` 217% CPU spin & move watchers/drains to batch scheduling** | **High / P1** (`triaged`) | `tools/tillr-watch/` (`wake.go`) + `tools/tillr-drain/` | Eliminate the busy spin in `tillr-watch wait` and run `tillr-watch`, `tillr-drain`, and background watchers at batch/low priority (`NI=15` / `SCHED_BATCH` / `ionice -c 3`) so they never preempt interactive sessions. | `H6` |

## Milestone 7 — Unattended Lane, Lease & Settlement Recovery

**Value delivered:** Restart and failure recovery return lanes to useful work without losing candidate evidence or duplicating settlement. **Why here:** Reliable store passes and explicit runtime dispositions let recovery distinguish abandoned work from live ownership. **Exit cutoff:** Reclaim dead-worker leases promptly, fingerprint `settle-failed` inputs and validate split-part criteria before settlement, recover detached slots, reap stale `run-live` records, auto-restage clean `stale-base` lanes, and preserve ending-call ownership over restart.

### 4. A drain that runs unattended

These designs keep one item’s failure from stopping the loop or reaching a person who did not need to be asked.

- [Normalize relative `--root`, `--store`, and spec paths with `filepath.Abs` for the detached gate supervisor](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/detached-gate-abs-paths.md):
  built on `main` (`8a7b07fc`, `bca98a87` under designer's decisions
  [`D-DGA1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/detached-gate-abs-paths.md#D-DGA1)–[`D-DGA3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/detached-gate-abs-paths.md#D-DGA3),
  which the owner may overturn) and graduated to `CURRENT`. Normalizes `--root`, resolved
  `--store`, and non-empty `--lane-root` with `filepath.Abs` in `loopFace`
  (`tools/tillr-drain/main.go`) and defensively normalizes `s.Root`, `s.Store`,
  `candidate.Worktree`, `gateDir`, `specPath`, `cmd.Dir`, non-empty `detachedGateSpec` path
  fields, and `s.Root`-derived gate output environment paths in `startOrAttachDetachedGate`
  (`tools/tillr-drain/drain/steps.go`) before spawning `--tillr-gate-supervisor` inside
  `candidate.Worktree`.

- [Trunk-proof quarantine commit anti-cascade guard](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-quarantine-cascade.md):
  built on `main` (`d116175c` under designer's decisions
  [`D-TPQC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-quarantine-cascade.md#D-TPQC1)–[`D-TPQC4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/trunk-proof-quarantine-cascade.md#D-TPQC4),
  which the owner may overturn) and graduated to `CURRENT`. Reads the
  `Tillr-Disabled-By: trunk-proof` Git commit trailer through shared
  `heavy.IsTrunkProofDisableCommit` to skip quarantine tips in heavy proof scheduling
  (`heavycadence.CheckDue`, `heavycadence.ShouldRun`, and `HeavyRunner.RunAttempt`) and refuse
  cascading disable commits or `fixer-main-*` filings in `Loop.landDisabledTests` with no
  cooldown, timer, or landing counter while continuing to prove manual edits to
  `[gate] disabled_tests` normally.

- [Restage or hold instead of looping on gate exit 4 (`--base` not ancestor of `--head`)](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-non-ancestor-precondition.md):
  built on `main` (`5f367f4d`, `29c5d590` under designer's decisions
  [`D-GNA1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-non-ancestor-precondition.md#D-GNA1)–[`D-GNA4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/gate-non-ancestor-precondition.md#D-GNA4)
  from an operator request that the owner may overturn) and graduated to `CURRENT`. Closes
  pre-gate ancestry bypasses (`nonLanding`, `BaseRef`, `early`, `fixer`/`remote-sync`, and bound
  `WorkerHeadSHA`/fork/reattach guards) and classifies `tillr-gate` exit `4`
  (`--base must resolve to an ancestor of --head`) as a non-retryable `candidate-record-mismatch`
  fault so off-base candidates replay onto their recorded base where safe or hold on the first
  failure instead of looping on `gate-no-verdict`.

20. [Why the drain cannot yet run a night alone](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/unattended-drain.md): eight structural
    gaps, each with a rule and a permanent scenario. First because the others fill in its rules.
    Its next step is its implementation plan.

25. [Shared-path serialization](reference/tillr-shared-path-serialization.md): exact-file path
    claims, first-write base refresh, `do-it-now` retirement, path-filtered pre-gate mechanical
    rebase, and same-owner examination lease reclamation (pre-dispatch `shared-path-held` holds
    later removed in `f2217ef5`).

26. [Green-trunk worker rebase](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md): built on `main`
    (`wr1`–`wr5` in `edea0bec`, `e05ad7ba`, `734f95c0`, `2473ea72`, `aff5af82` under
    [`OQ-WR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md#OQ-WR1)–[`OQ-WR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-green-trunk-worker-rebase.md#OQ-WR3)
    Option A) and graduated to `CURRENT`. Monotonic `<lane>/trunk-green.json` notices,
    preventative lane `git rebase` shim, `tillr-run lane-rebase` (`rebased-base.json` and
    `NodeBaseSHA` mapping), adapter turn-gap hooks, and pre-gate / between-node rebase.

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
  or `proctest`. Built on `main` in `97f4e5b9`; the intended `rk1` and `rk2` outcomes landed
  atomically, and the design and plan are now `stage: BUILT`.

- [Conflict-answer `write_scope` node-base binding and ancestor-safe settlement](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/conflict-answer-write-scope-base.md):
  built on `main` (`022152fb` under designer's decisions
  [`D-CAW1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/conflict-answer-write-scope-base.md#D-CAW1)–[`D-CAW4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/conflict-answer-write-scope-base.md#D-CAW4),
  which the owner may overturn) and graduated to `CURRENT`. Binds `conflict-answer@v1`
  `worker_session.node_base_sha` to the commit actually checked out in the node worktree
  (`base_sha` when starting on `base_sha`, `objector_head_sha` only when starting on
  `objector_head_sha`) and guards `fenceDiffBase`, `conflictAnswerDiffBase`,
  `conflictAnswerSettlementBase`, `settleNodeFormat`, `settleConflictAnswerMechanical`, `check`
  verdict base selection, and owner-question settlement so a non-ancestor or stale pre-merge
  `nodeBase` cannot trigger false `boundary-scope-escape` refusals.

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

14. [Detached trunk proofs across a loop restart](reference/tillr-restart.md#detached-trunk-proofs-across-a-loop-restart):
    built on `main` in `745c6cba` under the owner's 2026-11-27 Option A ruling
    ([`OQ-TPS1`](reference/tillr-restart.md#OQ-TPS1)) and graduated into
    [the restart reference](reference/tillr-restart.md#detached-trunk-proofs-across-a-loop-restart)
    and [the gate reference](reference/gate.md#after-merge-proof-and-the-green-pointer).

41. [An oversized item lands in parts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md): the accepted parts of a
    change land without the part objected to.

43. [Criterion repair](reference/criterion-repair.md): built on `main` across all four
    slices (`154bb082`, `c9d4e323`, `50999f3c`, `d55be1cf`) and graduated to `CURRENT`; a
    frozen criterion that was wrong when written or later stale is superseded with a reason by
    the design seat instead of closing its item.

### Additional reliability and consumer work

1. **Restore workflow, worktree, and recovery parity.** Unify `worktree-budget-overshoot` reporting, reconcile landed receipts, recover `run-link-missing` holds, discard stale donor branches, convert stale rebases into retryable `stale-base` refusals, show accurate `boundary-no-split` reasons, and roll external trunk commits that touch `roll.paths`.

2. **Reap dead zero-record `run-live` runs in-loop and enforce lane caps on restart.** Detect dead runs with 0-byte `run.record.json` (such as failed lazy-unpack launches) without waiting indefinitely in `run-live`, and enforce the configured ordinary lane cap when adopting reserved runs on restart.

3. **Prevent `heavy-repair-*` trunk repairs from starving behind ordinary queue items.** Schedule trunk heavy-repair items ahead of normal queue work so red-trunk repairs do not wait at the back of the queue.

4. **Allow `split-closing-extend` to settle a split parent as superseded instead of wedging on missing `split-extension.json`** ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/split-closing-extend-superseded-outcome.md), [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/split-closing-extend-superseded-outcome-plan.md)). Add an explicit structured `"outcome": "superseded"` payload to `split-extension.json` on `split-closing-extend` (validated against recorded unmet closing-check criteria and mechanically verified landed trunk evidence), add a `split_closed` terminal state to `candidate-landing.sm`, and settle the parent atomically in SQLite with `item.RecordFinding`, `item.Close`, and `drain.split-closing-closed` alongside a derived `closing-superseded.json` audit receipt so superseded split parents close cleanly and unblock dependents without wedging in `needs-you` (Flapboard `TILLR-457`).

5. **Allow `obstacle` ending calls when a background task is wedged instead of blocking in `run.ending-call-failed`, and align `access` obstacle requeue behavior.** Permit `obstacle` reporting on wedged/orphaned background tasks and keep `access` obstacle schema/requeue UX consistent.

6. **Prune or invalidate stale `rebased-base.json` when clearing a `settle-failed` fault.** Prevent cleared `settle-failed` faults from immediately re-faulting on the crashed run's un-pruned `rebased-base.json`.

7. **Allocate a fresh `run_id` on conflict-repair and reconcile `candidate-record-mismatch` lane HEAD on `retry --acknowledge unjudged`.** Prevent conflict-repair from re-dispatching an already-examined `run_id` into a zombie `staged` lease, and reset/reconcile the lane HEAD against `item_base_sha` on `retry --acknowledge unjudged` so restoring an old candidate does not cascade into `stale-base`. *(high priority)*

8. **Exclude mechanical merge conflicts from `retry-circuit-breaker` and route conflicted clean candidates to lightweight rebase.** Stop counting trunk-drift merge conflicts toward the 4-attempt `retry-circuit-breaker` and avoid full `work` + `capture` + `verify` rebuilds when a verified candidate only needs conflict reconciliation.

### Detached slot proof

1. [**Prove detached slots stay green on trunk and keep `TestArchitecture` green**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/detached-slot-orphan-recovery.md) ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/detached-slot-orphan-recovery-plan.md)). Exercise detached-slot startup, lease recovery, cross-process orphan cleanup, and Landlock-safe proof paths on the full green-trunk gate; do not relax the architecture test to make the proof pass.

#### Reliability campaign cases (Milestone 7)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **Lander `SQLITE_BUSY` leaving already-landed items as `land-harness-error`** | **Critical / P0** (stuck post-land state) | `tools/tillr-land/` + `tools/tillr-drain/drain/` | Reconcile items that already carry a final landed receipt when `tillr-land` exits `4` on `SQLITE_BUSY` so landed items close cleanly instead of staying `in-queue` as `land-harness-error`. | `R4` |
| **Dead worker leases projecting as `invalid cross-table state tuple`** | **Critical / P0** (stalls healthy `in-queue` items) | `tools/tillr-drain/drain/` + `tools/tillr/statepartition/` | Reap or reconcile dead-PID lane leases before state projection so healthy `in-queue` items never stall behind false `invalid cross-table state tuple` blocks. | `R5` |
| **Red-trunk regression pileup & concurrent heavy-proof CPU storms** | **High / P1** (CPU storms & red-trunk pileup) | `tools/tillr-drain/drain/` (heavy-proof scheduler) | Single-flight heavy proofs on the newest trunk tip and throttle concurrent heavy-proof launches so red trunks do not trigger multi-proof CPU storms or regression pileups. | `R10` |
| **`conflict-answer` orphaned-workflow restart loop** | **High / P1** (runaway restart burn) | `tools/tillr-drain/drain/` (`conflict-answer` scheduler) | Bound and reconcile orphaned `conflict-answer` restarts so a single item cannot loop 100+ times on an orphaned workflow. | `R9` |
| **Dedicated judge slot & auto-consume answers** | High (`triaged`) | P1 (Holds) + `tools/tillr-drain/drain/` | Reserve a dedicated judge slot (or priority bypass above build agent cap) so finished candidates do not starve behind build lanes; auto-schedule judge runs for `run-unjudged` holds; auto-consume recorded answers on `node-answer-unread` holds on the next tick. | `R3`, `H1` |
| **Post-relaunch dead-keeper liveness & NFF push classification** - **shipped** | High (`triaged`) | `tools/tillr-view` + `tools/tillr-drain/drain/` + `tools/tillr-run` | Dead-keeper PID liveness and non-fast-forward push classification are shipped at `242fe28d`. Remaining scope is keeper-log deduplication and `pi-scout` cost/pricing. | `H8` |
| **Closed items leaving `ORPHANED` runs** | High (`triaged`) | `tools/tillr-view/` + `tools/tillr-drain/` | Ensure closed items never leave `ORPHANED` runs in `tillr-view running`. | `R5` |
| **Orphaned closed lane leases & `express_lanes` cap** | High (`triaged`) | `tools/tillr-drain/` | Release lane leases held by orphaned closed items, prevent `preserve-failed` wedge, and fix `express_lanes=3` cap starving idle ordinary lanes. | `R5`, `H1` |
| **Rebase stale-base candidates on `exit 4` & recreate `rewrite-history` worktrees** | High (`triaged`) | `tools/tillr-drain/` + `tools/tillr-land/` | Rebase candidates onto `main` when `exit 4` gate fails from missing checks on a stale base, and recreate missing carried-candidate worktrees after `rewrite-history`. | `R7` |
| **Verify process ancestry/cwd for `lane-run-children-live` & filter `-judge` coordinator records** | High (`triaged`) | `tools/tillr-drain/internal/procguard/` | Require process ancestry/`TILLR_RUN_ID`/cwd ownership for `lane-run-children-live` instead of `/proc/*/cmdline` substrings, and omit non-process `-judge` parent coordinator records from `tillr-drain workers`. | `R5` |
| **Default `tillr-drain loop` step flags to `tillr-loop` adapters & align `observeSlotIdle` with AIMD/desks** | High (`triaged`) | `tools/tillr-drain/` | `observeSlotIdle` AIMD alignment shipped at `26bfad6c4`; remaining work: default `--gate`, `--land`, and `--verdict` to `tillr-loop` adapters (validating in `--check`), default built-in `git-lean` `definition.json` `hooks` to `tillr-loop gate/verdict/land` (or document `--gate`/`--verdict`/`--land` in the `whale/SKILL.md` `git-lean` runbook), exclude desk-serialized queues from `observeSlotIdle`, and expose AIMD / backend-cap state in `tillr-view running` and `why --json`. | `H6`, `H4` |
| **Recover `claim class differs` split parents, exempt `split-closing` & reconcile landed `run-unjudged`** | High (`triaged`) | `tools/tillr-item/`, `tools/tillr/statepartition/`, `tools/tillr-drain/` | Pre-validate or recover `claim-class-mismatch` on completed split parents, exempt `split-closing` runs from `blocked-with-running-attempt` (and suppress transient `final-receipt-on-open-item`), and reconcile `run-unjudged` items already landed on trunk. | `R4`, `R5` |
| **Acquitted candidate circuit-breaker trap & `conflict-answer` landing tuple** | **Normal / P2** (strands acquitted & answered items) | `tools/tillr-drain/drain/` | Land acquitted (`pass-inherited`) candidates instead of tripping `retry-circuit-breaker`, and transition parent items cleanly after `conflict-answer@v1` landings so no invalid state tuple remains. | `R4`, `H1` |
| **Stale-base trunk-obstacle return & preserved dirty-lane retry** | **Normal / P2** (retry friction) | `tools/tillr-drain/drain/` + `tools/tillr-item/itemmeta/` | Rebase trunk-obstacle returns onto current `main`, and reconcile preserved dirty worktrees before retry (`lane-holds-uncommitted-work`). | `R5`, `H2` |
| **Post-relaunch over-cap & `side-duty-failed` alarms** | **Normal / P2** (post-relaunch lane accounting) | `tools/tillr-drain/` + `tools/tillr-run/` | Reconcile post-relaunch `3/1` lane over-cap and persistent `side-duty-failed` alarms. | `R6`, `H8` |
| **Honor `decouple_trunk: true` in `settleTrunkAlreadyRed`, refuse invalid check declarations & accept `resolved-elsewhere` split parts** | Normal (`triaged`) | `tools/tillr-drain/drain/trunk.go` + `tools/tillr-drain/internal/gatespans/` + `tools/tillr-drain/internal/splitclosing/` | Honor `decouple_trunk: true` for declared heavy checks in `settleTrunkAlreadyRed` so they do not file `fixer-main-*` or hold lanes `trunk-already-red`, match `timeout_ms is required for tier ` in `GateCheckDeclarationError` so invalid candidate check declarations do not spin in `gate-no-verdict`, and accept `resolved-elsewhere` with `commit:<sha>` in `RequiredPartSatisfied`. | `H5`, `H1` |
| **Self-reconcile `settle-failed` items that already hold a current trunk landing receipt** | Normal (`triaged`) | `tools/tillr-item/item/terminal_evidence.go`, `tools/tillr-drain/drain/` | Idempotently reconcile `settle-failed` items to `landed` (and clear the fault) during `trunk-proof` / settlement recovery when a current, unreverted landing receipt already exists on trunk instead of looping on `already-landed`. | `R4` |

#### Longer-horizon follow-ups (Milestone 7)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Judge build artifact cleanup, `git-lean` conflict rebase & `agy` background-cmd guard** | Normal (`triaged`) | `tools/tillr-drain/drain/` + `tools/tillr-run/backends/agy/` + `yolo-packs/tillr/skills/whale/` | Clean untracked build artifacts left by failed/preserved judge verification runs so lanes do not stall on `lane-holds-uncommitted-work`; add a targeted rebase + re-verify path when an approved `git-lean` candidate hits a land conflict; prevent `agy` worker turns from exiting `RESULT: done` while background test commands remain pending; treat prior clean `queue-stalled`/`drained` exits as expected restarts in `drain-unrequested-start`; clarify `whale` Rule 1 so routine harbor ops execute without asking. |
| **In-loop reaping of dead zero-record `run-live` runs** | Normal (`triaged`) | `tools/tillr-drain/internal/selfheal/` + `tools/tillr-drain/drain/` | Detect and reap runs whose OS worker process has exited (e.g. early exit-1 before writing `run.record.json`) with a missing or 0-byte `run.record.json` during live ticks instead of leaving the item wedged in `run-live` until `tillr-drain restart`. |

## Milestone 8 — Consumer Workflows Across Repos

**Value delivered:** The same workflow contracts hold outside tillr’s own checkout. **Why here:** Consumers can build on the recovery behavior of the preceding milestones. **Exit cutoff:** Cover the tooling-objection hold (`TILLR-531`), bounded design-answer loops and docs lint repair (`TILLR-532`), external `--store` paths, non-landing charter parity, idempotent `sync`, `doctor` and push diagnostics, and mixed-seat preflight.

<a id="milestone-2-active-consumer-bugs-and-unattended-drain-polish"></a>

### Wave 3: Consumer Features, Cross-Repo Workflows & Ergonomics

5. **P3: Deliver open consumer feature requests and remaining Stage-1 Efficiency Wave items.**
   - Complete the remaining ~10 Stage-1 Efficiency Wave items (express fast-path straight to build, selective reader re-run after objections, pre-stage quota check, and AIMD gate-burst decoupling).
   - Complete the remaining consumer feature tasks: [Tiered scratch placement](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc.md) (1 remaining build task), [Drain `[scope] owns` and `[tools.<name>]` profiles](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scope-owns-tool-profiles-and-cooperative-locks.md) (2 remaining build tasks), [External origin-commit lifecycles and cross-machine landing reconciliation](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/external-origin-commit-lifecycles.md) (reconcile commits pulled from `origin/main` against open items and fire post-land external-ticket feedback hooks; `D-EOC1`–`D-EOC6` settled, ready for planning), [Headless event-driven roadmap-sync mode](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/headless-roadmap-sync.md) ([plan seed](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/headless-roadmap-sync-plan.md); pluggable `[[origin.watch]]` starting with conditional-ETag `tillr-origin-watch-gh`, piloted on `tillr` and `yolo-jail`), and a first-class ad-hoc read-only scout command following the active `scout` seat profile.
   - **[Seat skills, judge blinding, and the Git landing flow](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/seat-skills-and-landing-flow.md) ([plan seed](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/seat-skills-and-landing-flow-plan.md)):** Configurable required skills per seat injected into the static briefing prefix, un-fenced user skills across backends, and visible judge-round reporting.

#### Wave 3 Consumer Features & Ergonomics Index

**High priority: compare DeepSeek providers on one seat.** Let the operator list provider
and model choices for one role, such as `build`, and rotate through them in order. Reuse
[shared seats](reference/tillr-muse-backend.md) with `pick: round-robin` rather than
adding another scheduler. Document a working example with two providers serving the same
model. Keep single-choice policies unchanged.

- Verify A → B → A across new assignments, including concurrent claims and a drain restart.
  Resuming a run must not consume another turn. Show when a quota window delays a choice.
- Report sample counts, elapsed time (median and 95th percentile), successes, failures,
  retries, tokens and cost by seat, provider and model. Separate queue wait from execution.
  Preserve the original choice and attribute each attempt to the provider that ran it.
  Show unknown values as unknown. Test with two scripted providers, including a failure
  and a retry, without paid calls. These are observations of different jobs, not a paired
  comparison of identical inputs.
- Include a shared-provider overload followed by successful replacement on another provider.
  Keep the first failure visible. Count tasks separately from requests and billed attempts;
  do not infer either from a final task status or change defaults from an unpaired sample.

### 5. Items: how work enters, is sized and is repaired

The item model is the foundation for review routing and seat selection.

39. [The vocabulary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-vocabulary.md): worktrees and scratch belong to items
    (*The item graph is the whole path* is promoted to
    [Tier 0](#tier-0-queue-escalation-and-graph-correctness) above). First because the entries
    below assume it.

40. [Scheduling and notifications](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-scheduling-and-notifications.md): the
    scheduling pass decides only which ready node runs next. Six slices, in order.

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

47. [The idea pipeline](design/tillr-idea-pipeline.md): item kinds, the typed lineage edge and
    the lineage view. Its item kinds wait on entry 3.

48. [Work reaches tillr through several doors](design/tillr-intake-paths.md): each way work
    enters ends in one stored item record.

49. [Provisional design documents](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md): capture a prompt and
    its first questions on the trunk before the worked design pass.

- **Acting on document dependencies and question blockers without holding on whole documents**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-document-dependencies-and-question-blockers.md)). Tasks `ddq1`
  through `ddq6` are built on trunk (`67293339`, `2127d3a5`, `81e0a35e`, `f47b2a9a`, `b4cc372c`,
  `56f34a57`, `e50cef15`) after
  [`OQ-DDQ1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1)–[`OQ-DDQ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4)
  were pruned under the open-question gate; graduated to `docs/reference/`.

- **In-doc audit tracking for designs waiting on owner OQs, and strict non-design folder routing**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/design-audit-tracking-for-ephemeral-store.md)). Implements the owner's
  2026-12-02 ephemeral-store ruling (`R-DA1`) with a mechanical top-level `design-audit:`
  frontmatter stamp (`D-DA1`–`D-DA4`) and generic allowlist-or-`stage:` folder routing (`D-DA5`,
  designer's decisions the owner may overturn). All four slices (`DA-B1` through `DA-B4`) wait on
  no open question.

- **[Design graduation criterion roadmap target resolution](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/graduation-criterion-roadmap-path.md):**
  built on `main` (`fd76c28b` under designer's decisions
  [`D-GCR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/graduation-criterion-roadmap-path.md#D-GCR1) and
  [`D-GCR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/graduation-criterion-roadmap-path.md#D-GCR2), which the owner may overturn)
  and graduated to `CURRENT`. Generated `item-graduate-design-<slug>` graduation criteria resolve
  configured `SyncInput.Roadmaps` and `.tillr.toml` `[sync] roadmaps`, naming one configured path
  and otherwise using `the repository roadmap`, while leaving existing open graduation items
  unchanged. Which designs graduate, and how their sources are deleted, is settled in
  [the graduation-scope design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/built-design-doc-graduation-scope.md).

- **Per-drain `.tillr/local.toml` sync overlay and no-sync `intake_sources`**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/local-sync-overlay-and-no-sync-intake.md),
  [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/local-sync-overlay-and-no-sync-intake-plan.md)). Adds `[sync] enabled`
  (default `true`), an untracked `[sync]`-only overlay loader (`settings.ReadWithOverlay` layering
  `.tillr.toml` < `.tillr/local.toml` < `--config-overlay` < CLI flags, preserved across trunk
  reloads), `--config-overlay` and `--no-sync` on `tillr-drain loop` and `tillr-item sync`, and
  clean no-op `item.sync` handling when sync is disabled or a store charter's `intake_sources`
  omits `sync-*` ([`D-LSO1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/local-sync-overlay-and-no-sync-intake.md#D-LSO1)–[`D-LSO5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/local-sync-overlay-and-no-sync-intake.md#D-LSO5),
  designer's decisions from the operator request that the owner may overturn). Build
  slices `lso1` and `lso2` wait on zero open questions.

- **Drain `[scope] owns` allow-list, `[tools.<name>]` profiles, and cooperative ownership locks**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scope-owns-tool-profiles-and-cooperative-locks.md)). Adds `[scope] owns`
  positive path allow-lists (with opt-in per-item `items.shared_paths` exceptions validated against
  `deny-list.json`), named `[tools.<name>]` profiles in `.tillr.toml` selectable via `--tool <name>`
  on `tillr-drain loop` and `tillr-drain keep` (preserved across `keep --restart` and trunk
  reloads), pre-gate and `tillr-land` (`ReasonScopeViolation`) enforcement, and cooperative `flock`
  JSON lease files under `<git-common-dir>/tillr-scope-locks/` that fail fast when two live sibling
  drains claim overlapping `owns` globs
  ([`D-SO1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scope-owns-tool-profiles-and-cooperative-locks.md#D-SO1)–[`D-SO7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scope-owns-tool-profiles-and-cooperative-locks.md#D-SO7),
  designer's decisions from the operator request that the owner may overturn). Build
  slices `so1` through `so4` wait on zero open questions.

- **Add `--body`/`--body-file`, interactive TTY stdin guard, and stdin docs to `tillr-item request`**
  ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-request-body-and-tty-guard.md),
  [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-request-body-and-tty-guard-plan.md)). Adds mutually exclusive
  `--body` and `--body-file` flags (tracked via `fs.Visit` with `item.MaxIdeaWords+1` bounded
  reads), a `github.com/mattn/go-isatty` interactive TTY stdin guard (avoiding the Unix `/dev/null`
  `os.ModeCharDevice` false positive) that fails fast with an actionable hint instead of hanging on
  stdin, explicit stdin/flag documentation and examples in `--help` and
  [`tools/tillr-item/README.md`](../tillr-item/README.md#filing-a-request), and unit test
  coverage ([`D-RBG1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-request-body-and-tty-guard.md#D-RBG1)–[`D-RBG5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-request-body-and-tty-guard.md#D-RBG5),
  designer's decisions from the operator request that the owner may overturn). Build
  slice `rbg1` waits on zero open questions.

- [Prevent `item-state landed` from overwriting post-land sync promotion to `plan` seat](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/post-land-sync-design-promotion.md):
  built on `main` (`21fc4c3f` under designer's decisions
  [`D-PLS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/post-land-sync-design-promotion.md#D-PLS1)–[`D-PLS3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/post-land-sync-design-promotion.md#D-PLS3),
  which the owner may overturn) and graduated to `CURRENT`. Invalidates `l.syncedSHA` under
  `l.actors.SyncMu` before `l.refreshDocuments` in `Loop.syncPostLanding` (and calls
  `syncPostLanding` in `Loop.recoverJudgePublication`) so a concurrent `startSyncActor` pass at
  `trunkAfter` cannot suppress post-land reconciliation after `completeItem` runs
  `item-state landed`, leaving mirrored `item-design-*` items immediately dispatchable in
  `state=in-queue`, `seat=plan`.

24. [Refused pushes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-refused-push.md): when the remote branch has moved, replay
    unpublished commits onto it instead of holding every later publication.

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

59. [Seat profiles and one-command switching](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md) and
    [live changes to drain capacity](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config.md)
    ([implementation plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config-plan.md)): named policies an operator
    switches while the drain runs. The remaining per-user lane-default implementation is
    [`D-LD12`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config.md#7-decision-ledger), tracked by
    [Task ld6](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config-plan.md#task-ld6-per-user-lane-defaults-and-express-environment-parity).

60. [The `claude` run adapter](reference/tillr-claude-backend.md) and
    [the landing call](reference/tillr-landing-call.md): built on `main` across pi, Claude Code,
    and `native` (`6079c019`, `c9455679`, `10302089`, `2bd05bd3`), with
    [`OQ-LC1`](reference/tillr-landing-call.md#OQ-LC1) settled (Option A, idle-until-proven
    worktree retention), and graduated to `CURRENT`.

For standalone adapters, test a custom brief with literal braces, a writable log directory
and a working directory matching the target. Remove inherited session identity while
preserving required certificates and explicit runtime settings. On macOS, include the
lane shims and child cleanup in the native execution check (missing procfs in `tools/tillr-run/run/{children,liveness,settled}.go` is now tolerated). For standard Pi, count a
response once even if a tool turn repeats usage and only `responseId` identifies it.
Preserve provider-reported cost rather than replacing it with an estimate.

### Later reliability backlog: Active Consumer Bugs and Unattended Drain Polish

1. **Target tooling-worktree defects accurately.** Ensure tooling-worktree defects target the right diff and judge brief.

2. **Finish lean-charter consumer follow-ups.** File split-closing defects automatically, collapse duplicate repeated-refusal alerts while a split advances, and add a periodic post-landing smoke signal for repositories without a green ref.

3. **Stop `sync-design` from re-queuing in-review `stage: DESIGN` documents with open questions.** Avoid withdrawing verdicts and re-queuing in-review design documents that still have open questions on every trunk landing.

4. **Warn in `tillr doctor` and drain startup on empty `tier: heavy` gates and unconditional pre-commit `go test ./...`.** Fail fast or warn before launching lanes when `after-merge` heavy proof is configured with zero `tier: heavy` checks, or when `.git/hooks/pre-commit` runs `go test ./...` unconditionally in lane workers.

5. **Fix `tillr-item sync`, `tillr-push`, `tillr-watch`, CLI JSON, and AGY diagnostics.** Avoid reporting `created` on malformed `sync` outputs or hijacking existing design documents, clarify `tillr-push` upstream startup wording and add `tillr doctor` remote validation, align `tillr-watch wait --owner` defaults and docs, suppress spurious `condition-cleared` alerts on faults, align CLI `--json` outputs and `tillr doctor` checks, capture AGY idle background-wait diagnostics cleanly, and deduplicate per-tick circuit-breaker log spam.

6. **Fix non-landing charter drain friction.** Align `TILLR_OUTPUTS_DIR` vs `RunDir(root)` artifact paths when `--store` sits outside `<root>/.tillr`, make `agy-home` pack captures relocatable for non-landing charter launchers, resolve or clear non-landing `conflict-run-*` holds, and let `tillr drain why` honor the store's recorded charter and workflow configuration. *(high priority)*

7. **Let workers propose an outside condition** ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-outside-condition-holds.md), [build order](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-outside-condition-holds-plan.md)). `TILLR-443` resumes obstacles that match a probe the repository already declares. Still open is the plan's `oc5` through `oc10` order, then the worker's `OBSTACLE: condition` settlement in `oc3`.

8. **Harden `LEFT-UNDONE` matching, post-run structured-output repair, mixed-seat preflight, and AGY cost reporting.** Normalize quotes and whitespace in `LEFT-UNDONE` matching, offer a lightweight structured-output repair prompt when a `design` seat exits 0 without JSON, preflight mixed-seat requests before half-running them, and populate `usage_cost_usd` and `child_cost_usd` on AGY run records.

9. **Stop 15s `tillr-item sync` tight retry loops on already-landed items.** Skip or self-reconcile items that already hold a current landing receipt instead of emitting `drain.sync-refused` every 15s without backoff.

### External ticket waits

1. **Wait on an external ticket and resume when it resolves.** Depends on the outbound filing work (`etb5`) in the [external ticket bridge](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/external-ticket-bridge.md) and on [outside-condition holds](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-outside-condition-holds.md); confirm whether the resume is automatic and file a gap item if not. Source: `TILLR-413-experiment-charter-multi-charter-or-lightweight-drains`.

#### Reliability campaign cases (Milestone 8)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **Multi-lane `gate-policy` defaults & onboarding** | **High / P1** (slow default multi-lane throughput) | P2 above + `config/tillr/gate-policy.json` | Ship faster built-in multi-lane `gate-policy` defaults (`after-merge`, `auto_revert: true`, `lane_base: "tip"`, `heavy_cadence: 120m/30c`, `cap: 6`) or a startup/`tillr doctor` warning; lead onboarding docs with `gate-policy.json`, affected-package fast checks, and bulk commands (`tillr-view waiting`, `tillr-drain clear-fault --all-matching`); add optional `request` to `sync-plan` lineage propagation and transitive `sync-plan` child unpause when `dispatch-scope --unpause` is used on a `sync-design` parent. | `H2` |
| **Compiled Go `git` lane shim, targeted `go test` / `--help` & `git bundle` allow-list** | High (`triaged`) | `tools/tillr-run/shims/` + `tools/tillr-drain/drain/` | Replace the 0.6–2.0s bash `git` shim with a compiled Go helper, allow targeted single-package `go test` and read-only `tillr` / `tillr-gate` invocations (including `--help`) under `live-store`, allow read-only `git bundle list-heads`/`verify`, and pass pre-gate checks to review briefs. | `H3` |
| **`bash-shim` `DEBUG` trap in Nix wrappers** | High (`triaged`) | `tools/tillr-run/` + `tools/tillr-shim/` | Fix `bash-shim` `DEBUG` trap in Nix wrappers causing oversized `proc-exec.jsonl` and 900s `agy` timeouts (also affects builtin/variable logging). | `H4` |
| **`blocked` items with `conflict-design` refuse retry** | High (`triaged`) | `tools/tillr-drain/` + [conflict-design retry and answer staging](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/conflict-design-retry-and-answer-staging.md) (`D-CDHR1`; staging is [`D-CDHR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/conflict-design-retry-and-answer-staging.md#D-CDHR2)) | Allow `tillr-drain retry` / auto-dispatch for `state=blocked` items with raised `conflict-design`. | `R2` |
| **Principle-Zero `request-roadmap-missing` false refusal** | High (`triaged`) | `tools/tillr-item/` | Fix `request-roadmap-missing` false refusal on Principle-Zero-promoted requests when a matching roadmap milestone already exists. | `H2` |
| **Widen Principle-Zero `write_paths` for `design` & deduplicate synced roadmap items** | High (`triaged`) | `tools/tillr-drain/internal/boundary/` + `tools/tillr-item/item/` | Widen `write_paths` to `docs/design/*` and configured roadmaps when Principle Zero promotes to `seat: design`, and detect/supersede overlapping roadmap items when design/plan docs sync. | `H2` |
| **Fix `TILLR_OUTPUTS_DIR` custom `--lane-root` mismatch, `unreadReportRepeats` & `owner-only-owed` precedence** | High (`triaged`) | `tools/tillr-run/`, `tools/tillr-drain/`, `tools/tillr-view/` | Derive `TILLR_OUTPUTS_DIR` from repo `root` to match `checkNodeOutputs`, remove `isDesignDecision` exemption in `unreadReportRepeats`, and prioritize unfinished `blocked_by` over `owner-only-owed`. | `R9`, `H4` |
| **`tillr doctor` / `loop --check` invalid gate check validation & exit-4 misclassification** | **High / P1** (`triaged`) | `tools/tillr-cli/doctor.go` + `tools/tillr-drain/drain/` + `tools/tillr-gate/` | Run `tillr-gate checkfiles` validation in `tillr doctor` and `tillr-drain loop --check` so invalid check JSON (such as `timeout_ms` on `tier: fast`) fails fast before agent runs, and classify `tillr-gate plan` exit 4 as a check-declaration/config fault rather than `installed-gate-fault`. | `H4`, `H5` |
| **`tillr item sync --roadmap` silent skip of `planning-actions: none` docs** | Normal (`triaged`) | `tools/tillr-item/` | Emit an explicit `skipped (planning-actions: none): <path>` line (including in `--dry-run` output) when a roadmap-linked `DECIDED` design doc is skipped due to `planning-actions: none`. | `H4`, `H8` |
| **`sync-plan` duplicates open/landed `request` items targeting the same `*-plan.md` tasks** | Normal (`triaged`) | `tools/tillr-item/` | Deduplicate or skip `sync-plan` task generation when open or landed `request` items already cover the same `*-plan.md` tasks so parallel duplicates do not cause merge-conflict churn. | `H4`, `H8` |

#### Consumer feature follow-ups (Milestone 8)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Monorepo `[scope] owns` & `[tools.<name>]` partitioning** | High (`in_progress`) | [Drain `[scope] owns` & `[tools.<name>]` profiles](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scope-owns-tool-profiles-and-cooperative-locks.md) | All four build slices landed on `main`: `so1` (`046e5c87`, `[scope] owns` and `[tools.<name>]` profiles), `so2` (`ad10a641`, `items.shared_paths`), `so3` (`f03712cb`, `tillr-land` `ReasonScopeViolation`), and `so4` (`f8c5abdb`, `tillr-drain` `--tool` and cooperative `<git-common-dir>/tillr-scope-locks/` `flock` leases); companion plan retired via designer reconciliation on 2026-12-20 pending design graduation to `BUILT`. |
| **Ad-hoc read-only scout command** | High (`triaged`) | [Designer scouts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md) + `tools/tillr-run` | Add a first-class ad-hoc read-only scout CLI command (`tillr scout` / `tillr run scout`) accepting a prompt/question, optional `--format markdown\|json`, output path, and parallel fan-out of N independent read-only scouts; dispatch strictly on the configured `scout` seat from `--policy` / `.tillr.toml` with tillr cost/token/quota accounting and zero queue-item or git mutation. |
| **Enforce `design-doc` OQ walkthrough and `prose-style` in compliance gate** | High (`triaged`) | `tools/tillr-drain/internal/reviewcheck/` + `config/tillr/` | Update the `design-document-style` compliance brief and rules to enforce 4-beat open-question walkthroughs (with no internal IDs in options) and `prose-style` rules (including no em-dashes). |
| **`tillr-item` / `tillr` CLI ergonomics & `idea` consolidation guide** | Normal (`triaged`) | `tools/tillr-item/`, `tools/tillr-drain/`, `tools/tillr-watch/`, `tools/tillr/` | Standardize positional `<id>` and `--reason`/`--why`, support `clear-fault --item --all-matching`, `accept-rewrite` `rewrite-history` hint, `sync --help` block example, `list --json/--all`, `idea` `[intake]`/`[sync]` hints, `tillr init` hint, `watch` subcommand `--help`/single-pass validation, and `idea` queue consolidation guidance. |
| **Multi-roadmap `dispatch-scope --roadmap <path>` focus filter** | **Normal / P2** (high multi-roadmap ergonomics) | `tools/tillr-drain/` (`dispatch-scope`) | Add a repeatable `--roadmap <path>` flag (plus `--clear-roadmaps`) to `tillr-drain dispatch-scope` that admits open items synced from the named roadmap(s) and their transitive dependency and descendant closure alongside `request,idea,comment,doc-triage`, while leaving all other roadmaps paused. |
| **Separate machine-local lane counts from committed `.tillr.toml`** | **Normal / P2** (repo hygiene & agent clarity) | `tools/tillr-drain/` + `docs/reference/` | Keep machine-local lane counts and runtime overrides out of committed `.tillr.toml` and make local runtime storage obvious to operators and agents. |
| **Best-effort `git fetch --tags` on remote push / trunk sync** | Normal (`triaged`) | `tools/tillr-drain/` (`push_state.go` / `internal/remotepush`) | Whenever `tillr-drain` already talks to `origin` (post-landing remote push or trunk sync), run a best-effort, non-fatal, short-timeout `git fetch --tags --quiet origin` so local `git describe --tags` stamps stay fresh without failing pushes or landings offline. |
| **Declarative named `gpu`/`cpu` resource locks in `tillr-drain`** | Normal (`triaged`) | `tools/tillr-drain/` + workflow step definitions | Support declarative named resource locks (such as `gpu` and `cpu`, or arbitrary lock names with configurable concurrency caps) in `tillr-drain` scheduling and step definitions so CPU-only test lanes run concurrently while GPU-bound renders serialize natively without consumer lockfiles. |
| **Checklist-implied workflow routing on `item request` & `workflow_args` on companion plans** | Normal (`triaged`) | `tools/tillr-item/` | Allow `config/tillr/checklists/<name>.json` to declare an optional `workflow` field for `tillr item request --checklist <name>` routing, and support `workflow_args` on companion-plan tasks and HTML item blocks instead of rejecting with `workflow-needs-args`. |

#### Longer-horizon follow-ups (Milestone 8)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Non-landing charter ergonomics, warm `agy` reuse & `completes: "hook"` fixes** | Normal (`triaged`) | `docs/design/`, `tools/tillr-item/`, `tools/tillr-drain/` | Settle non-landing media/authoring charter patterns and warm `agy` `conversation_id` reuse; accept `artifacts:<dir>` in `--resolves-via`; hold read-only `no_commit` judges on `complete: false` without retry/no-op alerts; fix `criteria-unjudged` on `complete: true` and `skippable` `kind: command` `run-link-missing`; default `completes: "hook"` charters to `brief-template-non-landing.md` (with shipped `backends/` fallback) and verify profile adapter/auth availability in `tillr drain loop --check`. |
| **Repo-scoped named seat profiles & `tillr-item reopen` polish cycles** | Normal (`triaged`) | `tools/tillr-drain/` + `tools/tillr-item/` | Discover repo-scoped named seat profiles (e.g. `config/tillr/profiles/`) in `tillr drain profile`, and add `tillr-item reopen <id> --why ... [--max-cycles N]` for bounded post-completion polish cycles. |
| **Standalone `tillr-run` adapter ergonomics (`--bespoke-brief` & `--scrub-env`)** | Normal (`triaged`) | `tools/tillr-run/` + [consumer contract](reference/tillr-consumer-contract.md) | Add an explicit `--bespoke-brief` flag on `run-*` adapters (keeping fail-closed `brace-literals` checks for `tillr-drain`), document the standalone bespoke-brief recipe in [tillr-consumer-contract.md](reference/tillr-consumer-contract.md), and add opt-in `--scrub-env` / allowlist support on `tillr-run exec` reusing `native.IsSecretEnvKey`. |
| **Non-landing `may_replace`, `evaluator_slot` & parallel `ending-capability` fixes** | High (`triaged`) | `tools/tillr-drain/` + `tools/tillr-run/` | Allow `may_replace` repo workflows when the target root is not a Git repository and surface `graph_revisions` rejections in `tillr item show` / loop logs; write `brief-kind` beside `evaluator_slot` (`# Judge candidate`) briefs so `preflight.sh` does not require `## Method`; write `ending-capability` for parallel group leaders (`-g1-<hash>`) and prevent exited-0 siblings from staying orphaned in `running` (`run-link-missing`). |
| **Human-friendly item naming & aliases** | Normal (`triaged`) | `tools/tillr-item/` + `tools/tillr-view/` | Encourage or support readable item names / promoted aliases alongside opaque `item-request-*` IDs across CLI and Observatory views. |

## Milestone 9 — Faster Verification & Throughput Parity

**Value delivered:** Verified landings take less time without weakening the proof they carry. **Why here:** Compare throughput after the drain can recover unattended and run consumer workflows consistently. **Exit cutoff:** Deliver affected-test profiles, safe cache and shard reuse, and failed-checks-first re-gating. Verify Wave-Shaper (`ws1` onward), Already-Resolved Evidence Scout hints and `pc20` fail open, then run a blinded comparison with direct isolated agents.

### Wave 1: Precomputed context and turn caps

The [context graph](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/precomputed-context-and-incremental-digests.md) links each briefing to the facts it needs. Tasks `pc1` through `pc7` landed, including brief injection and the evaluation harness. The [completion audit](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/precomputed-context-and-incremental-digests-plan.md#completion-audit-2026-12-12) identifies eight remaining tasks. The [323-transcript study](https://github.com/mschulkind-oss/tillr/blob/main/docs/research/node-log-context-analysis.md) measured discovery work, not savings.

On 2026-12-14, `go -C tools/tillr-trace run . --store /workspace/.tillr/state.db eval-mine --limit 30` returned 30 successful runs from only seven items: 24 build and six classify. This is not a representative comparison. [Check the evaluation sample](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/precomputed-context-and-incremental-digests-plan.md#task-pc16-test-context-evaluation-coverage) before paying for replays. Correct the compaction thresholds (`pc8`), connect the cache to briefs (`pc9`) and check freshness (`pc14`) before relying on cached answers. Then complete routing, digests, measurements, triage evidence and targeted expansion.

### Later review-cost backlog: Forward-Progress Ratchets and Cheaper Reviews

Reduce review cost and bank verified progress without admitting the later platform backlog.

1. **Deliver the [partial-delivery and forward-progress ratchets](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/partial-delivery-and-forward-progress-ratchets.md).** Cover the ratchet binary roll cache, partial judge landing, bounded re-review, early split with banking, breaker progress banking, non-test heavy-red forward fixes, per-check pass banking, selective donor carry-over, offer-check wall pause, and failed-checks-first re-gating. Complete the remaining decisions at [`OQ-PFR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/partial-delivery-and-forward-progress-ratchets.md#OQ-PFR1) through [`OQ-PFR7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/partial-delivery-and-forward-progress-ratchets.md#OQ-PFR7).
2. [Judge-accepted incremental landing (`ACCEPT-PARTIAL`, `D-JL42`)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/accept-partial-landing.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/accept-partial-landing-plan.md)): implements Mechanism 2 on the owner's
   2026-12-18 ruling — adds the `accept-partial` judge outcome, `remaining` list, and
   `request_partial_followups` transactional single-follow-up filing in `tools/tillr-item`
   (`ap1`), then wires drain gate/landing routing, form-rejection resume, and judge brief updates
   in `tools/tillr-drain` with unit tests and `yolo-packs/tillr` mirror sync (`ap2`, zero
   open-question waits; up-front plan-seat sizing before attempt 1 is deferred to its own
   `sizing` follow-up to be evaluated against
   [proportionate ceremony](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md)).
3. **Add the zero-cost front door for `conflict-answer` `check`.** Put a deterministic path and symbol linter in front of the expensive [check seat](reference/tillr-conflict-answer-check.md).
4. **Drop the unused `open` step from `scouted-design`.** Remove the expensive step in [designer scouts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md) ahead of the unified Context DAG and Designer Context pass.
5. **Make split decisions cheap and early.** Complete lean-charter consolidation on `git-lean`, move `split-call` to the cheap `plan` seat, and let workers end `work` nodes early with a split.

### Tier 1–2: Fast tests, caching, and drain decomposition

Second priority (2026-12-03 direction): bring `go-test-tillr-drain` and the fast gate under budget, parallelize and cache test work, and split the drain package into single-job internal packages before general feature work.

1. [Sub-package boundaries and native `t.Parallel()` test isolation for `tools/tillr-drain/drain`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-subpackages-and-parallel-tests.md):
   shrinks `go-test-tillr-drain` below the two-minute pre-gate budget; all open questions
   ([`OQ-DPT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-subpackages-and-parallel-tests.md#OQ-DPT1) through
   [`OQ-DPT3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-subpackages-and-parallel-tests.md#OQ-DPT3) and parent
   [`OQ-DPD1`](reference/tillr-drain-package-decomposition.md#OQ-DPD1)) are settled and slices
   `dpt-s8b` through `dpt-s8d` are unblocked.

2. [Skipping test work whose result is proved unchanged](reference/gate-test-caching.md):
   content-keyed input digests and read
   sandboxing that eliminate redundant test runs across commits; remaining tasks `gc5`–`gc6` wait
   on zero open questions.

3. [Cutting trunk-conflict cost: stale bases, post-verify repair, pre-gate checks, and shared documents](reference/tillr-trunk-conflict-cost.md):
   settled under designer's decisions
   [`D-TCC1`](reference/tillr-trunk-conflict-cost.md#D-TCC1) through
   [`D-TCC4`](reference/tillr-trunk-conflict-cost.md#D-TCC4) and
   [`OQ-TCC1`](reference/tillr-trunk-conflict-cost.md#OQ-TCC1) Option A (`12efcd7a`) from an
   operator request (which the owner may overturn). Task `tcc1` is built on `main` (`95bd48b0`,
   alongside sibling `s4` in `339795ff` and `JudgeReceipt` carry-over in `d24bb8f0`); remaining
   tasks `tcc2` and `tcc3` are unblocked with zero open questions.

4. [Declare `tools/tillr-roll/` in `read_tests` for drain-listing tests under Landlock](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landlock-drain-listing-edges.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/landlock-drain-listing-edges-plan.md)): adds `tools/tillr-roll/` to
   `read_tests` for `TestSelectionRules`, `TestOverBudgetPackageRunsTargetedTestsPreMerge`, and
   `TestDrainNameParity` in `tools/gate/go-test-edges.json` so narrowed `go-affected --landlock`
   runs can read `tools/tillr-drain`'s local `../tillr-roll` replace target (`ldle1`, zero
   open-question waits).

5. [Isolate `GOCACHE` under Landlock with a read-through overlay so `EACCES` cannot poison shared `modindex` entries](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/landlock-gocache-isolation.md):
   built on `main` (`d5aa2486` under designer's decisions
   [`D-LGCI1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/landlock-gocache-isolation.md#D-LGCI1)–[`D-LGCI4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/landlock-gocache-isolation.md#D-LGCI4),
   which the owner may overturn) and graduated to `CURRENT`. Moves shared `GoCacheDir` from
   `ReadWrite` to `ReadOnly` in `landlock.BuildPolicy`, redirects `GOCACHE` into `<scratch>/go-cache`
   at the `landlock-exec` boundary via `Policy.ChildEnv`, and attaches the stdlib-only
   `tillr-gate gocache-overlay` `GOCACHEPROG` helper so Landlocked test binaries read warm shared
   artifacts without ever writing `permission denied` `modindex` entries into `/home/agent/.cache/go-build`.

6. [Deflake drain loop tests that fail under heavy parallel load](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-parallel-loop-test-deflake.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-parallel-loop-test-deflake-plan.md)): reproduces and eliminates
   the parallel `-race` timing dependence (rejected/held candidates and double-counted runs)
   across five `t.Parallel()` tests in `tools/tillr-drain/drain/` without removing parallelism,
   masking with sleeps, or relaxing `TestArchitecture` (`dpl1`, zero open-question waits).

7. [Breaking the drain package into single-job internal packages](reference/tillr-drain-package-decomposition.md):
   splits `tools/tillr-drain/drain` into single-job internal packages so test packages stay small,
   parallel, and conflict-free (`e11`–`e22`).

9. [Declare `tillr-watch` build edge for `tillr-run/run` in `go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-run-watch-build-edge.md)
   ([build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-run-watch-build-edge-plan.md)): adds
   `github.com/mschulkind-oss/tillr-watch` to `builds` and `build_tests` (scoped to
   `TestTriageExecRecordTriageWritesToRelativeStore`) under `github.com/mschulkind-oss/tillr-run/run`
   in `tools/gate/go-test-edges.json` plus a Landlock policy regression subtest so `go-edges` parity
   passes on trunk and narrowed Landlock runs grant read access to `tools/tillr-watch` (`rwbe1`,
   zero open-question waits).

### Token efficiency and spend reduction

<a id="milestone-token-efficiency--spend-reduction"></a>

Promoted per the owner's 2026-12-07 direction directly after `statemap` core drain migrations to
cut per-run token spend, eliminate duplicate work, and keep expensive seats focused on planning
and judgment:

1. [What a designer reads itself and what goes to scouts](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md):
   design and plan sessions use cheap scouts for search. Tasks `rs1`–`rs5` are built.
   Four tasks in [the companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts-plan.md) remain, and none waits on an
   open question: `rs6` (plan-seat bounds, [`OQ-RD3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD3)), `rs7` (the
   rest of the partly built [`D-RD6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#D-RD6)), `rs8` (the Pi child
   ceiling, [`D-RD7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#D-RD7)) and `rs9` (the subagent hook exemption,
   [`D-RD8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#D-RD8)). [`OQ-SD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-SD1)
   is open for the owner and holds only the `scouted-design@v1` stopgap.

2. [Who chooses an item's seat, and what the plan step is for](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md):
   replaces the upfront plan step and the restart after a failed verify
   ([`OQ-PSS3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-plan-step-and-seat-selection.md#OQ-PSS3) settled 2026-12-07 on Option B, unblocking `subagent-policy-and-enforcement`).

3. [Planning and model tiering](design/tillr-planning-node-model-tiering.md): run more build
   items through the planned workflow so cheap models handle bounded mechanical steps and spend
   can be measured cleanly. Ordered after seat selection and designer/plan scouts.

4. **Declared cheap checks that answer a worker inside its offer call before candidate intake**
   ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-offer-checks.md)): built on `main` (`5151a154`, `b9207e3f`,
   `a1e9fd49`, `7b3fa49d`) under [`OQ-OCH1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-offer-checks.md#OQ-OCH1)
   (`tier: "fast"` by default with optional `"offer": true | false` overrides, `budget_ms <= 10000`)
   and designer's decisions [`D-OCH1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-offer-checks.md#D-OCH1)–[`D-OCH4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-offer-checks.md#D-OCH4)
   (which the owner may overturn), and graduated to `CURRENT`.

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

7. [Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers](reference/trunk-fixer-scoping-pre-dispatch-and-briefing.md):
   single-cause per-package scoping with empty-log guards and `fixer-package-busy` serialization,
   focused pre-dispatch tip verification, refusal-time splitting of pre-existing and newly-pinned
   cases, bounded cross-fixer brief handoff with narrow reproduction commands, and non-starving
   moving-trunk filing / held-fixer handling. All five tasks (`tfs-s1` through `tfs-s5`,
   `D-TFS1`–`D-TFS5`) are built on
   `main` (`91cef49a` with `eb22d116`/`5c2111f9`/`39d308ad`, `27599493`, `49d9c24a`, `c5644e0c`,
   and `264b3c44`), and the reference is graduated to `CURRENT`.

8. [Adaptive model routing and prompt-cache preservation without upfront LLM judges](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation.md)
   ([plan seed](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation-plan.md)):
   preserves warm prompt caches across retries and revisions with `tillr-trace` cold-prefix
   telemetry, adds opt-in attempt-based builder cascade and cross-family critique on `standard` and
   `design` tiers, evolves whole-profile failover into per-seat degradation with rule-firing logs,
   and mines `state.db` wheel-spin for hand-written rule tuning; waits on owner rulings
   [`OQ-AMR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation.md#OQ-AMR1) through
   [`OQ-AMR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation.md#OQ-AMR3)
   (`D-AMR1`–`D-AMR5` settled 2026-12-09).

### 3. A gate that names what failed

Third by rule 2: each of these is a place where a red check costs more than the fault behind it.

- [Per-check targeted green, scope-aware `red_cap`, and fail-fast targeted fixer re-proof](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green.md):
  prioritized at the front of section 3 per the owner's 2026-12-01 direction. All four open
  questions ([`OQ-TG1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green.md#OQ-TG1) through
  [`OQ-TG4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green.md#OQ-TG4)) are settled as Option A; slices
  `TG-B1` through `TG-B7` are built. The final slice, `TG-B7`
  ([`D-TG8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green.md#D-TG8)), stops an ordinary candidate gate early
  when it fails a check already known red on the trunk. Hints are isolated per check, and a
  hinted failure runs again in full before it can be inherited. All three tasks in its
  [implementation plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/per-check-targeted-green-plan.md) are complete.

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

10. [The gate](reference/gate.md): graduated to an evergreen reference (`stage: CURRENT`); the
    single classifier of check results, affected-test runtime, `build_tests` narrowing, `SIGQUIT`
    triage, and [`OQ-GR4`](reference/gate.md#OQ-GR4)–[`OQ-GR7`](reference/gate.md#OQ-GR7)
    are built, leaving only the unbuilt upstream drift probe
    ([`D-GR12`](reference/gate.md#D-GR12)).

11. [Repairing a red trunk proof while newer landings advance the trunk](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-repair-on-moving-trunk.md):
    first among these proof and gate designs because unverified input-touch deferrals leave a red
    trunk proof unrepaired while newer landings keep advancing the trunk. The build waits on the
    owner's choice of repair rule.

12. [Catching same-tool documentation and contract regressions in the pre-merge gate](reference/fast-gate-same-tool-proof-misses.md):
    ahead of the larger test-caching and flaky-judgment builds because wiring static documentation
    checks and fast drain contract tests into pre-merge selection is a small change that stops
    landings from turning the trunk proof red in the tool they edited. Built on `main`: the zero-build
    docs checks are wired into `go-affected` in `0459d0c9` and the fast hold-reason contract tests in
    `a94590d0`, under [`OQ-FGM1`](reference/fast-gate-same-tool-proof-misses.md#OQ-FGM1) Option A
    (pruned in `8c74bf50`); the design graduated to `docs/reference/` in `de797b69`, with retired
    companion-plan links removed in `4c4563fa`.

15. Landing velocity: a landing tier that runs before the trunk moves and a rolling tier that runs
    on the trunk, built in shadow first. It has no design document; the gate it would change is
    described in [the gate reference](reference/gate.md).

16. [A failure is diagnosed, not waited out](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-failure-diagnosis.md): a
    failure is fingerprinted from its own text, and a deterministic one blocks its items on one
    diagnosis ticket. After landing velocity because it reads that tier's results.

17. [The trunk fixer's gate](reference/gate.md#the-trunk-fixers-gate): the fixer gets the gate any candidate
    gets plus the checks it names. Its fork-release reporting leaves with entry 4.

- *Declared cheap checks inside `offer`* - promoted to [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction) above.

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

- [Unify disabled tests and known-red trunk checks into one adapter-driven Known-Red ledger](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/known-red-ledger.md):
  sits directly behind test-runner adapters because unifying quarantine and base-replay acquittal
  through `gate.adapter.*` eliminates whole-tree leaf-selector freezes and wasted CPU on unrelated
  lanes.

- **A passing verifier judgment survives a clean loop rebase onto a newer trunk**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md)): built on `main`
  (`d90a0b77`, `d24bb8f0` under designer's decisions
  [`D-VJR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md#D-VJR1) and
  [`D-VJR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-verifier-judgment-across-rebase.md#D-VJR2) from an operator
  request, which the owner may overturn) and graduated to `CURRENT`. Completed passing
  `JudgeReceipt`s carry over across clean loop rebases via worktree-free `RebasePreservesTree`
  verification so only the gate runs on the rebased candidate.

- [Goldfish CLI anti-rot probes and gate check](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/goldfish-cli-anti-rot.md):
  built on `main` (`d3f83f99`, `a98f77bc` under designer's decisions
  [`D-GAR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/goldfish-cli-anti-rot.md#D-GAR1)–[`D-GAR6`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/goldfish-cli-anti-rot.md#D-GAR6),
  which the owner may overturn) and graduated to `CURRENT`. Repository-root `goldfish.json`
  covers `statemap` and all 14 `tillr*` binaries (13 at Level 2, `tillr-roll` and `tillr-bridge`
  at Level 0) with read-only and refusal probes, validated by fast `TestGoldfishManifestValid`,
  enforced by build-tagged `TestGoldfishCLIAntiRot` (unconditional Layer A pure-Go probes plus
  optional Layer B `goldfish check --level N`), and wired into the heavy `goldfish-cli` gate
  check (`tools/gate/checks/goldfish-cli.json`).

23. [One evidence registry, and no whole-suite runs in lanes](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md):
    built and graduated to `CURRENT` (Phases 1–5 built; [`OQ-ER1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)
    Option A closed Phase 6 with registry write authority strictly outside worker runs). The gate,
    the trunk proof, and a worker's brief trust one recorded result instead of running a check
    again, paired with the two-seam whole-suite guardrail (`tillr-gate shards` and the lane `go`
    shim).

27. *Heading off landing conflicts early and repairing each at the lowest cost* - promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

28. [A check on a designer's answer to a conflict](reference/tillr-conflict-answer-check.md): an
    answer that names a symbol or key the tree does not have is caught before it lands.

- *Scoping, pre-dispatch verification, and cross-fixer briefing for trunk fixers* - promoted to
  [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
  above.

### 6. Review before landing

Sixth: no agent reads a change before tillr lands it, and these designs add that reading. Behind
section 5 because a review returns to an item through the graph that section builds.

52. [A review before every code landing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-diff-review.md): an agent that did not
    write the change reads the diff as it will land.

53. [One compliance check on what an item is about to commit](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-design-document-check.md):
    a cheap agent holds a commit to written policies, never to logic.

54. [Review and compliance routing by kind of file](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md): which
    changed files trigger entries 52 and 53, and which rulebook each is checked against.

- *Shortening verify rounds* - promoted to
  [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
  above.

55. [Review comments on a design](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-review-comments.md): built on `main` across
    `rc1`–`rc4` (`2127d3a5`, `63022b94`, `0bef1e71`, `949cf458`) and graduated to `CURRENT`. The
    standing rule, FIFO `comment` track at `desk-<doc>`, native `docquestions` reader,
    `ReviewAdapter` seam, `tillr item comment` CLI, and post-save canonical reply receipts.

### 7. Seats and models

Seventh because it lowers the cost of every run and stops nothing when it is missing.

56. *Who chooses an item's seat, and what the plan step is for* - promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

57. *What a designer reads itself and what goes to scouts* - promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

58. *Planning and model tiering* - promoted to
    [Milestone: Token Efficiency & Spend Reduction](#milestone-token-efficiency--spend-reduction)
    above.

61. [Replaying recorded tasks against several models](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/model-benchmarks-from-drain-records.md):
    its first step, copying the shortlisted task records, runs no model.

### Additional reliability and consumer work

1. **Complete Context DAG and `/trace` polish.** Run the unified Context DAG and Designer Context pass, exercise `plan`, `judge`, and `design` seat backtests on the blind-pooling harness, and finish `/trace` Pass 4 follow-ups from the [Observatory redesign](reference/observatory-redesign.md).

2. **Bypass `reads` path filtering on `OBSTACLE: trunk` `base_sha` replays.** Force-run named `CHECKS` in `tillr-gate` when replaying a trunk obstacle against `base_sha` so checks whose `reads` filter does not match a zero-diff base still execute.

3. **Retain per-test, build, and candidate-range evidence in affected-test slowness profiles** ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/affected-test-cpu-profile-evidence.md), [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/affected-test-cpu-profile-evidence-plan.md)). Propagate per-check slowness profiles through `tillr-gate run --gate` -> `change-gate` -> `checks` -> `go-affected`, record accurate build/compile counts, attach the originating candidate range from `gate.change.json`, and stage reproducible changed-package evidence into generated `slow-check-*` repair lanes without changing test selection, correctness checks, CPU budgets, or shared caches.

4. **Grant scoped `tools/statemap/` reads to drain-building `tillr-store` test shards** ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/store-test-sandbox-statemap-reads.md), [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/store-test-sandbox-statemap-reads-plan.md)). Add `"tools/statemap/"` to `reads` and scope `read_tests["tools/statemap/"]` to the six drain-building `github.com/mschulkind-oss/tillr-store` tests in [`tools/gate/go-test-edges.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/go-test-edges.json), and lock the positive grant, unrelated-test denial, and absence of any repository-root grant with a source-named Landlock policy regression in [`tools/tillr-gate/shards/landlock_edges_test.go`](../tillr-gate/shards/landlock_edges_test.go) (`sts1`).

5. **Attach trunk rolling-proof logs to `fixer-main-*` and keep sandbox `TMPDIR` writable and `SUN_LEN`-safe for `sccache`.** Never attach a refused candidate's failure log to a trunk `fixer-main-*` item, and ensure agent/rolling-proof `TMPDIR` and `.pool-detached/slot-*` paths are writable and short enough for `sccache` sockets and compiler `.d` outputs.

6. **Stop `tillr-loop replay` from returning silent exit 0 on `scope: "change"` checks.** When `drain.base-replay` replays a `scope: "change"` check on a base SHA, either run the check or return a non-acquittal (`unknown`) outcome instead of exiting 0 as a false `green` and blocking trunk-fixer creation. *(high priority)*

### Fail-open accelerators and throughput proof

These hints never hold an item or add a required step. If they are missing, slow, or wrong, dispatch proceeds normally.

1. [**Build the Periodic Wave-Shaper**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/periodic-wave-shaper.md) ([plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/periodic-wave-shaper-plan.md)). One detached, cheap, read-only session looks at the next 20 to 30 runnable items and recent commits, then writes strict JSON hints that expire: `already_satisfied`, `path_hints` for `fp-2`, `sequence_or_bundle` and `risk_tier`.


3. [**Compact hot context off the dispatch path (`pc20`)**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/precomputed-context-and-incremental-digests-plan.md#task-pc20-wire-production-topic-overview-scout-compaction-and-queue-draining). `e127f780` wired the compaction queue, its lease and the scout that drains it. Check that work against the task's criteria, confirm on a live drain that hot topics get digests without delaying a launch, then close the task.

4. [**Make every fp-4 range audit accountable**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/fast-path-landing-and-batch-code-audit-plan.md#task-fp-4-reserve-and-run-one-detached-code-audit-every-10-landed-commits). Record the frozen range, verified close or failure, last-audited commit, and every filed or overflow finding; a timeout or malformed close must not advance the audit cursor.

5. [**Publish decision-grade `claude-floor` benchmarks**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/sandboxed-blind-benchmarking.md). Compare repeated, isolated, blinded task cohorts with direct isolated-agent throughput, including latency, retries, tokens, landings, and quality judgment; report enough uncertainty and per-case evidence to decide whether the floor is competitive.

6. [**Serialize final landing over disjoint parallel work**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/fast-path-landing-and-batch-code-audit.md). Preserve `fp-2`'s soft disjoint dispatch, then make final rebase, regeneration, verification, and publication one ordered writer path rather than serializing the productive lanes.

7. [**Use one risk-tiered verification path**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md). Select the smallest sufficient ceremony from the item's risk and change envelope, but keep the exact final tree and its regression evidence on one accountable verification path.

### Additional verification coverage

1. **Adopt the portfolio testing floor.** Add Go `-race` to the `.justfile` test recipe, add `coverage` (70% threshold), `fuzz`, and `mutate` recipes to `.justfile`, and wire Playwright E2E tests (`playwright.config.*` and `*.spec.ts`/`*.spec.js`) for the Web UI in `.justfile` and `.github/workflows/ci.yml`.

#### Reliability campaign cases (Milestone 9)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **Heavy-red attribution memoization & duplicate fixers** | High (`triaged`) | `tools/tillr-drain/drain/` (heavy-red / revert attribution) | Memoize failed revert attribution per `(tip_sha, candidate_landing)`; deduplicate active/`resolved-elsewhere` `fixer-main-*` items per failing check + trunk range; immediately release `acquitted as trunk-already-red` items when trunk advances past the red commit or the fixer is auto-cancelled. | `H5` |
| **Short-circuit gate and `judge-fresh` on `stated_ending=objection`** - **shipped** | High (`triaged`) | [Skip gate on objection ending](reference/skip-gate-on-objection-ending.md) | Slice `so1` shipped at `5c4477ef`: skips verification gates and `judge-fresh` when a writer node exits with `stated_ending.cause == "objection"`, routing directly via `Loop.routeObstacle` or `Loop.reportedBlock`. | `H3` |
| **Fail-fast `gofmt` gate ordering, `(head_sha, base_sha)` memoization & wrapper overhead** | High (`triaged`) | `tools/tillr-gate/` + `tools/tillr-drain/drain/` | Order fast `gofmt` checks ahead of heavy static analysis, skip redundant re-gates on unchanged `(head_sha, base_sha)` pairs, and eliminate 4–22s pre-gate/post-verdict wrapper overhead in `tillr-drain gate`. | `H5` |
| **Go check selection and resource limits** | High (`triaged`) | `tools/tillr-gate/` | Confirm the custom `go-affected` repair in a consumer checkout. Measure overlapping `lint-ci` and `test-fast` runs separately from checks in one gate plan. Keep declared reads, failing results and deadlines intact. | `R7`, `R10` |
| **Materialize workspace deps (`node_modules`, `.venv`) or setup hook in detached heavy-check slots** | Normal (`triaged`) | `tools/tillr-gate/` + `tools/tillr-drain/heavyrun/` | Automatically link/materialize workspace dependency directories (`node_modules`, `.venv`, etc.) or provide a declarative setup hook for detached ephemeral heavy-check slots so rolling heavy proofs do not require per-check bootstrap hacks. | `H5` |

#### Consumer feature follow-ups (Milestone 9)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Consumer efficiency wave & Context DAG** | High (`triaged`) | [Precomputed context DAG](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/precomputed-context-and-incremental-digests.md) ([plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/precomputed-context-and-incremental-digests-plan.md)) + [Proportionate ceremony](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md) | Consumer efficiency audits (`flapboard`, `forms-auto-review`, `yolo-jail`, `forms-auto-qa`) showing 50-85% non-build overhead. Close out once remaining Stage-1 Efficiency Wave items (express fast-path straight to build, selective reader re-run, pre-stage quota check, AIMD gate-burst decoupling) land and `pc7` before/after eval confirms gains. |
| **Node-level read-only replay & model backtesting** | High (`triaged`) | `tools/tillr-run` + `tools/tillr-trace` | **Partly shipped:** `tillr-trace backtest` is on main. The USD cost matrix and blinded judging are Stage 3. Still open: derive immutable, read-only replay runs from any historical workflow node (starting with the `work-then-judge@v1` `judge` node), using the recorded `head_sha`, `base_sha` and rendered brief and criteria without mutating the original item, store or trunk. Select cohorts by item, run, workflow and node, date window, or a balanced PASS/FAIL sample; fan out across candidate backends in isolated read-only worktrees; and emit a Markdown and JSON comparison with verdict agreement, false passes, false rejects, criterion overlap, token spend and wall time per model. |
| **Briefing & skill diet (`SKILL.md`, `brief-template.md`, `AGENTS.md`)** | High (`triaged`) | `yolo-packs/tillr/skills/` + `tools/tillr-run/backends/brief-template.md` + `AGENTS.md` | Trim `tillr-operating/SKILL.md`, `whale/SKILL.md`, `tillr-designs/SKILL.md`, `brief-template.md`, and `AGENTS.md` by moving deep reference tables and flag catalogs into on-demand `references/` files and live `--help`. |
| **Prevent and diagnose coarse heavy-check `reads` stalling parallel lanes** | Normal (`triaged`) | `tools/tillr-gate/`, `tools/tillr-drain/`, `tools/tillr-watch/` | Warn or lint in `tillr-gate plan`, `tillr-drain` startup, or `tillr doctor` when `tier: "heavy"` checks declare overly broad top-level `reads` prefixes or oversized monolithic suites, and call out the blocking check(s), overlapping `reads` prefixes, parked ready-item count, and remediation steps in `tillr-watch` and operator briefs. |
| **Fleet optimization scouts with profiler** | Discussion (`in_progress`) | [Periodic run-efficiency & bug-cluster audits](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/periodic-run-efficiency-and-bug-cluster-audits.md) | Fleet-wide discussion tracking profiler-backed optimization scouts across repositories; close once fleet scout findings are absorbed and automated via `tillr-audit`. |

#### Longer-horizon follow-ups (Milestone 9)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Bottom-end seat splits & `build-easy` routing** | Normal (`triaged`) | [Proportionate ceremony](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md) + `tools/tillr-drain/` | Support splitting zero-mutation floor seats (`scout`, `classify`, `test-run`, `triage`, `docs`, `edit`) onto cheaper backends and splitting `build` into `build-easy` vs. `build` vs. `tricky` by structural complexity (`files_touched`, `lines_changed`, `cross_module_span`), gated on `seatbench` + `tokenbadger` eval data before changing live defaults. |
| **`tillr-roll` / `go-test-shards` mount & cache fixes** | Normal (`triaged`) | `tools/tillr-drain/heavyrun/` + `tools/tillr-roll/` | Fix `TestSuiteGuardFailsAProofAimedAtTheRealRepository` when the durable scratch directory lives on a separate filesystem mount from the repo root, and resolve `go-test-shards` spurious `internal/abi` / missing `go-build` cache failures (`TestVersion`) and `drain` shard 0 `480s` timeouts. |

## Milestone 10 — Core/Policy Separation, Contracts & Platform

**Value delivered:** Projects can adopt or extend tillr without carrying another project’s policy or deployment assumptions. **Why here:** The platform builds on the proven core and keeps consumer contracts stable as legacy paths retire. **Exit cutoff:** Complete Declarative Domain Policy and core separation (`cb1`–`cb6`); retire `pack-sync` and legacy `git-landing`; cover package and upgrade contracts, Observatory Control Room and Benchmark Explorer, sandboxed blind pooling, multi-model judging, and Flapboard DAG routing with human gates.

### Declarative domain policy and core separation

<a id="milestone-declarative-domain-policy-and-core-separation"></a>

Ordered below the release cutoff after the `statemap` core drain migrations: tie core-and-charter separation together with declarative domain policy (borrowing Gas City's best ideas without bi-directional `gc` runtime coupling) so `chart` and other non-Git consumers are first-class citizens on the same queue-and-graph substrate. Legacy `git-landing` work is retired; `git-lean` is the sole Git charter.

1. [Declarative domain policy and core-vs.-domain boundary](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-domain-policy.md)
   (backed by [Gas City borrowing research](https://github.com/mschulkind-oss/tillr/blob/main/docs/research/gascity-borrowing.md)):
   umbrella architecture splitting domain-agnostic `tillr` core from Git specifics and
   setting the `.sm` / TOML / JSON three-format contract.

2. [P1: Declarative review and iteration loops](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-review-loops.md):
   first declarative build after `statemap` core migrations. Adds `extends`, `[vars]`,
   compile-time `condition`, layer-shadowed `description_file`, and orchestrator-driven `[check]`
   review-fix subtrees (`0`/`75`/`78`/nonzero exit split) to extract hardcoded post-gate review
   loops from `tools/tillr-drain/drain/`.

3. [P2: Declarative escalation ladders and retry/exhaustion policy](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-escalation-ladders.md):
   after P1 because it consumes loop stall/failure outcomes. Extracts `holdrules.Rules`,
   escalation rung chains, and transient retry `on_exhausted` policies into validated declarative
   config statically verified against `.sm` states and live executable handler registries.

4. [P3: Portable domain packs and no-fork overrides](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/portable-domain-packs.md):
   after P1 and P2 because it bundles charters, loops, ladders, checks, and watch rules into
   `packs.lock`-pinned domain packs with `[[patches.*]]` no-fork overrides and secret-by-pointer
   `credentials.toml`, extracting `git-lean` from core so `chart` ships a clean peer pack.

### Later carrying-cost backlog: Dead-Code and Carrying-Cost Strip-Down

<a id="milestone-0-top-priority-carrying-cost-and-dead-code-cleanup"></a>

Remove the legacy implementation paths and stale artifacts formerly collected in Milestone 0.

1. **Rip out legacy `git-landing` completely.** Make `git-lean` the sole embedded Git charter, migrate existing stores transparently on open, and delete `landing.json`, `GitLanding()` fallbacks, legacy watch rules, audit loops, and duplicate workflows.
2. **Delete dead `ItemWorktrees=false` branches.** Remove the toggle and all legacy non-item-worktree production branches and tests in `tillr-drain`.
3. **Delete legacy configuration and unused backend leftovers.** Remove retired `.tillr.toml` keys (`MaxPerRun`, `MaxOpen`, legacy `after_landing`, and old lane-count keys), delete `working_methods.ts` if unused, and trim unused `tillr-cli` and `tillr-roll` outputs from `pack-sync`.
4. **Audit and delete unused legacy workflows.** Remove unreferenced `scout-then-build@v1`, `scouted-design@v1`, and `design-from-scouts@v1` workflows and their mirrors.
5. **Delete unused Observatory mockups and retired plans.** Remove unreferenced mockup directories and finished or retired `-plan.md` files while keeping inbound links green.
6. **Graduate `stage: BUILT` design documents** ([design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/built-design-doc-graduation-scope.md)). Move finished designs into `docs/reference/`, delete the superseded design docs without leaving redirects, and update inbound links. `bdg-1` repoints the links to two existing redirects; `bdg-2` makes sync record the page, links and delete items together; `bdg-3` (after `bdg-2`) makes the `documents` gate refuse new redirects and link-breaking deletions; `bdg-4` (after `bdg-1`) deletes the existing redirects. No open question remains.

### 2. A core that carries only its own code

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
       [`tools/tillr-land/land/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-land/land/), and the check name `fork-build`
       that `landing.go` and `fork_rebase.go` treat specially.
     - The drain: `forkgate/` (the `tillr-drain fork-gate` face),
       `held_fork.go`, and the `.forks/lanes/`
       paths that [`workflow_arguments.go`](../tillr-drain/workflow/workflow_arguments.go)
       rewrites.
     - The roll tool: the `--pi` option of [tools/tillr-roll](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-roll/).
   - **Depends on:** entry 3.

5. **Remove the drain's rolling-program protocol.** The drain still parses the report format of a
   judging program that has been retired. Declared checks are the protocol now, and two readers of
   one answer disagree: `goAffectedCheckID` in the drain's `trunk.go` is
   `go-affected/affected-tillr-go-test-packages-pass`, which does not match the declared check id
   `go-affected` ([`go-affected.json`](https://github.com/mschulkind-oss/tillr/blob/main/tools/gate/checks/go-affected.json)).
   - **Outcome:** declared checks are the only protocol, and replay scoping recognizes the
     declared `go-affected` id.
   - **Where:** [`fork_check_triage.go`](../tillr-drain/remotesync/fork_check_triage.go),
     `legacy_watches.go`,
     `heavy_legacy_progress.go` in
     [`tools/tillr-drain/heavyrun/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-drain/heavyrun/), `runHeavyLegacy` in
     [`heavy_steps.go`](../tillr-drain/internal/gatespans/heavy_steps.go), and the `go-tool/`,
     `go-substrate/` and `gate-runner/` id prefixes in
     [`replay_go_affected.go`](../tillr-drain/internal/gatespans/replay_go_affected.go).
   - **Depends on:** nothing. It is behind entry 4 only because both edit the drain's
     heavy-check code and the fork removal deletes more of it.

6. **Give the pi run adapter a compatibility mode.** The adapter
   ([`tools/tillr-run/backends/pi/`](https://github.com/mschulkind-oss/tillr/blob/main/tools/tillr-run/backends/pi/)) requires a pi that
   can leave a tool call unanswered and answer it when the session is opened again (a *parked*
   tool call). It asks `pi --features` and
   [refuses](../tillr-run/backends/pi/README.md#required-pi-features) a pi that does
   not list `parked-tool-calls`. Upstream pi does not list it; the fork
   [mschulkind-oss/tillr-pi](https://github.com/mschulkind-oss/tillr-pi) does, and carries only
   what the adapter requires. The drain's `probePiEndingCapability` asks the same question and
   chooses the report footer for a pi without the feature, a choice the adapter's refusal now
   makes unreachable.
   - **Design direction - shipped:** [A blocking MCP call can replace harness-specific landing suspension](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/blocking-mcp-landing-tool.md) landed at `43ef532a`. It proposes `call-blocks`, where a stock MCP ending tool blocks on drain settlement, returns refusals in the live session, and a stock hook ends a successful run. Coexist with `call-suspends` until stock Pi and Claude Code pass on `git-lean`, then retire the private `parked-tool-calls` feature gate.
   - **Outcome:** stock harnesses can run without source forks. Pi without `parked-tool-calls`
     uses the blocking MCP form when its stock hook probe passes; `footer` remains the fallback
     for a backend without the required MCP or stop contract. The reduced-mode rules stay
     explicit, including any absent `$PI_CODING_AGENT_DIR/yolo-patched/{pi-subagents,pi-background-tasks}`
     or `yolo-packs/matt/pack.json` support.
   - **Shrink the fork:** every behavior tillr can provide itself leaves the fork, and what
     remains is offered upstream. Three things the adapter uses are in neither upstream pi nor
     the fork, and each needs one of: a named required feature, a replacement inside tillr, or
     a place in the fork.
     - The stop signal: [pausing](../tillr-run/backends/pi/README.md#pausing-and-continuing)
       sends SIGUSR1 and expects pi to stop at the next gap. A pi without that handler ignores
       it and is killed at the straggler bound. The candidate replacement is tillr stopping the
       worker at a tool-result boundary and reopening the session.
     - The sub-agent extension: the adapter relies on `PI_SUBAGENTS_TEMP_ROOT`, the
       `pi-subagents-v1` marker and `sessionFile` in `status.json`.
     - The background-task extension: [`land.ts`](../tillr-run/backends/pi/land.ts)
       reads the journal named by `PI_BACKGROUND_TASK_JOURNAL`.
   - **Unverified:** whether upstream pi's `turn_end` event carries the usage fields
     [`extract-report`](../tillr-run/backends/pi/extract-report) reads.
   - **Also:** `pi-build-agent-dir`, which
     builds the directory pi loads its extensions from, reads three things this repository does
     not have: `yolo-packs/matt/pack.json`, the extensions under `yolo-packs/matt/files/extensions`,
     and `bin/pi-forks.list`. It raises `missing yolo-packs/matt/pack.json on trunk` without the
     first. The outcome includes an agent directory built from what the tree holds.
   - **Depends on:** entry 4 for the fork paths the builder reads.
     [The landing call](reference/tillr-landing-call.md) owns the call form the features serve.

### Tier 0.5: Observatory Control Room (orthogonal `+1` berth)

Promoted per the owner's 2026-12-04 direction to run in parallel alongside Tier 0–2 on a dedicated `+1` ordinary berth (`--lanes 6`) because `tools/tillr-view/web/` and `tools/tillr-view/` do not contend with `tools/tillr-drain/`:

1. [Observatory Control Room: human-first introspection with on-demand drill-down](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-control-room.md):
   top-down redesign of the observatory into a plain-English four-view Control Room (`Pulse`,
   `Queue & Priorities`, `Trunk & Releases`, `Item Story`) backed by Tier 2 implementation
   forensics and four upstream tillr contracts (work category and priority band, per-pass
   slot-capacity attribution, native efficiency and queue-trend rollups, and plain-English reason
   and anomaly translation); [`OQ-OCR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-control-room.md#OQ-OCR1) through
   [`OQ-OCR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-control-room.md#OQ-OCR3) are settled as Option A
   (2026-12-04), ready for implementation planning and build.

### 9. Packaging and contracts

Last because it changes how tillr is delivered and nothing about what it does.

69. [Every tillr utility has a written contract](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-utility-contracts.md): what each
    provides and expects, kept by fast tests. Five slices wait on no question.

70. [Self-hosted building](design/tillr-selfhosted-build.md): tillr builds from what Git
    holds, so the pack's source copy can go. Related to entry 1, which decides the first build.

71. [What tillr changes for a consuming pipeline](reference/tillr-separable-parts.md) and
    [the unbuilt units of the core and charter split](design/tillr-core-and-git-landing.md#85-the-unbuilt-units):
    all five separable-parts slices (`s1`–`s5`: `7aca104c`, `e375b693`, `c988c8df`, `a3f0cb26`,
    `d6454051`) have landed while [`OQ-FQ7`](design/tillr-autoqa.md#OQ-FQ7) and
    [`OQ-FQ8`](design/tillr-autoqa.md#OQ-FQ8) remain blocked on AutoQA leaving the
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

- **Removing the design workflow's upfront `open` step**
  ([reference](reference/tillr-item-graphs.md#D-DWO1)). Built under designer's decision
  [`D-DWO1`](reference/tillr-item-graphs.md#D-DWO1) and
  [`OQ-RD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts.md#OQ-RD1) Option A (owner may overturn):
  `RequestDefaultWorkflow["design"]` defaults to `single-worker@v1` (`f2d0dda7`) while
  `scouted-design@v1.json`, `design-from-scouts@v1.json`, and
  `workflowProposalOnlyPredecessors` remain intact,
  [Task `rs4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology)
  landed the design-session briefing and skill updates (`ba3da96a`), and the design graduated into
  [`docs/reference/tillr-item-graphs.md`](reference/tillr-item-graphs.md).

30. [What the operator settles is settled inside tillr](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md)
    and [ended-item saves](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-ended-item-saves.md): each kind of hand action gets a
    taker inside tillr, `refs/tillr/ended/<run>` ends without hand deletion, and lane saves bound
    untracked files before Git hashes them. All slices wait on no question after
    [`OQ-OD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#OQ-OD1)–[`OQ-OD3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/operator-decisions-inside-tillr.md#OQ-OD3)
    were ruled on 2026-12-02.

33. [Convergence](reference/tillr-convergence.md): built and graduated to reference. A cold
    machine rebuilds the queue from the documents, drains it and shows every stopped item with
    the act that moves it. Delivery of the pack from Git stays with the
    [self-hosted build](design/tillr-selfhosted-build.md).

36. *The escalation ladder* - promoted to [Tier 0](#tier-0-queue-escalation-and-graph-correctness)
    above.

50. *(Promoted to [Milestone: Operational Audits on `composable-audit-loops` (`tillr-audit`)](#milestone-operational-audits-on-composable-audit-loops-tillr-audit).)*

<a id="milestone-3-lean-charter-completion-cheap-splits-blind-pooled-judging-and-audit-loops"></a>

### Regenerator retirement

1. [**Close out `fp-5` land-time regeneration**](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/fast-path-landing-and-batch-code-audit.md) - built 2026-12-24 ([build state](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/fast-path-landing-and-batch-code-audit-plan.md#build-state)). `b2f77c2b` gates the regenerated commit and retries the landing with that verdict, and `.tillr.toml` declares every path `pack-sync` writes. Remove the regenerator when `YOLO-JAIL-155` removes the mirror step.

### Later platform backlog: Benchmarking, Multi-Model Judging, and New Platform Features

1. [Run sandboxed blind benchmarks with `yolo-sandbox`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/sandboxed-blind-benchmarking.md). Isolate candidate arms and blind adjudicators so neither can inspect landed solutions or sibling runs. Resolve [`OQ-SB1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/sandboxed-blind-benchmarking.md#OQ-SB1), [`OQ-SB2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/sandboxed-blind-benchmarking.md#OQ-SB2), and [`OQ-SB3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/sandboxed-blind-benchmarking.md#OQ-SB3) before implementation planning.

2. **Add shared blind-pool adjudication and a precision/recall ledger.** Encode union-of-findings scoring in `tillr-trace backtest`, then reuse it for opt-in multi-model judging and live `tillr-drain` scoring.

3. **Build composable audit loops `cal1` and `cal3`.** Implement the audit engine and uniform Pi, Claude Code, and AGY check-in hooks from [composable audit loops](reference/composable-audit-loops.md).

4. **Remove the Pi fork.** Complete fork removal once the owner rulings on fork flags and retirement preconditions clear.

5. **Finish item checklists `ic3` through `ic5`.** Build the remaining slices from the [item checklist design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-checklists.md) and [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-checklists-plan.md); the earlier filing and criterion slices already landed, and [`OQ-IC1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-checklists.md#OQ-IC1) is pruned.

6. **Finish `statemap` runtime liveness `sml-7` and `sml-8`.** Add the `locks=`, `held`, `on_error`, and structured monotonic witnesses from the [liveness design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-liveness.md) and [strict checks plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-liveness-plan.md), then verify retry counters, terminal routing, and lock ownership in production paths. Preserve the closed decision record at [`D-SML8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-liveness.md#D-SML8).

7. **Build the Observatory Benchmark Explorer.** Add the read-only `/benchmarks` view from the [design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-benchmark-explorer.md) and [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-benchmark-explorer-plan.md), including backend discovery, leaderboard, Pareto scatter, disagreement matrix, and path-confined drill-down. [`OQ-BE1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/observatory-benchmark-explorer.md#OQ-BE1) is settled priceless under [`OQ-OR1`](reference/observatory-redesign.md#why-its-this-way), so the USD cost toggle remains in [Icebox](#icebox).

8. **Design Flapboard DAG, provenance trust, and human-gated routing.** Connect Tillr to Flapboard's cross-project DAG and consume upstream provenance/trust metadata in charters so charters decide what runs unattended vs. what escalates, while preserving ephemerality, canonical storage, charter boundaries, and owner control. Flapboard's side of the bridge contract is now settled: link ownership stays in `.tillr/state.db` (`external_ticket_links`), outbound human gates call `POST /v1/requests` (`decision | approval | action`), and ticket/graph/watch surfaces expose additive `self_filed`, `all_dependencies_fulfilled`, and `ticket.response_recorded` fields.

9. **Add bounded iterative judge-fix loops and composable judge-revise sub-DAGs.** Support bounded `fix -> build -> judge` workflow loops (`max_cycles` and stop conditions, building on [declarative review and iteration loops](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-review-loops.md)) and reusable, parameterized `judge -> optional-revise` sub-DAG templates with score-to-change attribution.

10. **Add typed artifact provenance edges, transitive closure CLI, and disposition/taint gate.** Support typed `inputs`/`outputs` artifact provenance edges in the `record_version: 1` envelope orthogonal to queue `depends_on`, add a read-only `tillr item closure <id> --json` DAG query, and support orthogonal artifact disposition (`good` | `active` | `superseded` | `rejected` | `quarantined`) with evaluation notes and taint gating over `rejected`/`superseded` ancestors.

11. **Add an `experiment` charter fragment (launch, wait, analyze) and multi-charter drain ergonomics.** After cb1-cb6 of [composable charters](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/composable-charters-and-bug-lifecycle.md), compose multiple charter kinds (such as `experiment` or visual-polish loops) beside `git-lean` in one store and drain, so a long remote job holds no lane or agent slot while it waits, with per-item or per-section charter binding from `docs/roadmap.md` and unified observability across kinds in one store. Local experiments stay ordinary lanes under the AIMD controller ([operating ruling 3.8](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction)). Source: Flapboard `TILLR-413-experiment-charter-multi-charter-or-lightweight-drains`.

12. **Add per-kind escalation ladders with a fix-and-resume rung.** Extend the [declarative escalation ladders](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/declarative-escalation-ladders.md), which today are one ladder per pack, so a kind can route each obstacle class differently. A tooling obstacle goes to a design seat that files in-tree fix items, blocks the originating item on them, and resumes it when they land. Source: `TILLR-413-experiment-charter-multi-charter-or-lightweight-drains`.

13. **Reject generated defects whose criterion cannot be checked in a lane.** Before filing a `defect-*` item, require its criterion to be checkable inside a lane, such as a command the filer ran. Otherwise route the evidence to a design seat instead of filing. The mechanism is not yet designed; the ephemeral-command filter in [ephemeral tooling obstacle routing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/ephemeral-tooling-obstacle-routing.md) is the nearest existing rule. Source: `TILLR-413-experiment-charter-multi-charter-or-lightweight-drains`.

14. **Add an optional per-kind external concurrency cap.** Let a kind declare a cap against an external system (such as EC2 account or cost limits) without adding a local CPU or agent pool. Source: `TILLR-413-experiment-charter-multi-charter-or-lightweight-drains`.

15. **Add post-hoc drain efficiency metrics (`tillr-view efficiency` and Observatory Pulse card).** Compute landing rate, lane utilization, median landed `build` duration, retry multiplier, goodput/overhead, and top non-landed `seat:end_cause` leaks dynamically from raw `runs` and `events` across arbitrary `--window` / `--since`/`--until` ranges and optional `1h`/`6h`/`1d` buckets from the [design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-efficiency-metrics.md) and [build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-efficiency-metrics-plan.md) (`ef1`–`ef3`, zero open-question waits under designer's decisions [`D-EF1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-efficiency-metrics.md#D-EF1)–[`D-EF8`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-efficiency-metrics.md#D-EF8); Observatory stays strictly priceless under [`OQ-OR1`](reference/observatory-redesign.md#why-its-this-way)).

#### Reliability campaign cases (Milestone 10)

| Work Item | Impact & Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar | Campaign cases |
| :--- | :--- | :--- | :--- | :--- |
| **Graduation write-fence catch-22** | **Normal / P2** (doc-graduation holds) | `tools/tillr-drain/internal/boundary/` | Widen graduation write fences so design-to-reference graduations do not wedge after their linked design is `BUILT` or terminal. | `H2` |
| **Zero-relaunch `tillr` pack upgrade blocked by non-binary pack surfaces (`files`, `skills`)** | Normal (`triaged`) | `yolo-packs/tillr/` + `tools/tillr/setupcheck/` | Embed/self-extract or trim remaining non-binary pack surfaces (`files`, `skills`) so `yolo pack upgrade tillr` activates completely live without requiring a jail relaunch (paired with `yolo-jail` hot-activation support). | `H8` |
| **Live pack-upgrade schema skew, older-schema restart handoffs & store-migration guard** | **High / P1** (`triaged`) | `tools/tillr/store/`, `tools/tillr-drain/restart/`, `tools/tillr-watch/` | Running loops now stop instead of writing `settle-failed` holds on `schema version N is newer than supported version M`. Remaining work: land `D-RSC1`/`D-RSC2` ([older-schema restart handoffs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/restart-older-schema-compatibility.md)) and guard non-loop `OpenMigrated` callers (such as `tillr-watch`) from migrating a store out from under an older active loop lease. | `R6`, `H8` |

#### Consumer feature follow-ups (Milestone 10)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Prebuild shared `tillr-*` binaries on roll & quiet launcher** | Normal (`triaged`) | `yolo-packs/tillr/programs/` + `tools/tillr-roll/` | Prebuild shared `tillr-*` binaries into `~/.cache/tillr/bin/` once on roll (eliminating ~40s cold-start rebuilds) and print the `tree=... hash=...` launcher banner only on `built` or verbose mode. |
| **Consolidate `tillr` pack programs & trim payload** | Normal (`triaged`) | `yolo-packs/tillr/` | Consolidate the 12 separate `[[program]]` entries and trim non-runtime files from the pack payload. |
| **Typed artifact provenance edges, closure CLI & disposition/taint gate** | Normal (`triaged`) | `tools/tillr-item/` + `tools/tillr/` | Add typed `inputs`/`outputs` provenance edges in the `record_version: 1` envelope (orthogonal to `depends_on`), a read-only `tillr item closure <id> --json` ancestor-DAG command (non-zero on taint or missing refs), and orthogonal artifact disposition (`good` \| `active` \| `superseded` \| `rejected` \| `quarantined`) with `good[]`/`bad[]` notes and taint gating over `rejected`/`superseded` ancestors. |
| **Generalize `bundle` artifacts for visual QA & Observatory PNG previews** | Normal (`triaged`) | `tools/tillr-drain/`, `tools/tillr-run/`, `tools/tillr-view/` | Make `entry.json` optional on non-competition `bundle` outputs (or add a generalized artifacts-dir output type), make per-file and total size caps configurable beyond 2 MiB / 16 MiB, render inline PNG previews in Observatory (`tillr-view`), and support optional evaluator artifact-inspection binding alongside `RecordJudge` locators. |

#### Longer-horizon follow-ups (Milestone 10)

| Work Item | Priority | Owning Area / Design | Concrete Remaining Scope & Closeout Bar |
| :--- | :--- | :--- | :--- |
| **Exact-commit pre-tag release gate & `prose-style` `CHANGELOG.md`** | Normal (`triaged`) | `.github/workflows/`, `scripts/`, `tools/release-gate/`, `CHANGELOG.md`, `Justfile` | Add the two-phase pre-tag release gate workflow, `CHANGELOG.md`, release/changelog scripts, `Justfile` `release` recipe, and `docs/reference/release-process.md` so `audit-release-gate` passes. |
| **Mid-graph approval gates, bounded judge-fix loops, composable judge-revise sub-DAGs & node input caching** | Normal (`triaged`) | `tools/tillr-drain/workflow/` + `tools/tillr-view/` | Support mid-graph `owner-only` approval pause gates, bounded iterative `fix -> build -> judge` workflow loops (`max_cycles` / stop condition), parameterized `judge -> optional-revise` sub-DAG templates with score-to-change attribution, and content-hashed `cache_key` node input-closure caching across attempts. |
| **Untrusted-source provenance, CaMeL structural isolation & `item.published` post-push hook** | Normal (`triaged`) | `tools/tillr-item/` + `tools/tillr-drain/` + `docs/design/` | Propagate `provenance`/`trust`/`sensitivity`/`source_ref` on `tillr-item request`, isolate untrusted ticket text from privileged control-flow/gate decisions, and emit an `item.published` hook on `origin/main` push. |
| **OSS audit hygiene & release-gate compliance** | Normal (`triaged`) | `yolo-jail.toml`, `.gitignore`, `.github/workflows/`, `tools/release-gate/`, `docs/reference/` | Remove legacy `.git/hooks/pre-commit`; move machine-local `[requests.*]` out of `yolo-jail.toml` into gitignored `yolo-jail.local.toml`; add release-gate scaffolding (`CHANGELOG.md`, release/changelog scripts, `Justfile`, `ci.yml` `workflow_dispatch` `sha` + `CI-release-` concurrency, `release-request.yml`, `tools/release-gate/`, gated `release.yml`, and `docs/reference/release-process.md`). |

## Recently shipped

- **Consumer defects pruned from the backlog on 2026-12-24.** Each is on `main`: the Flapboard bridge runtime (`TILLR-139`, `361ca12f`); detached worktree removal and configured roadmap paths (`TILLR-157`, `47bec0a8`); judge amends that skip repository hooks (`TILLR-161`, `f0f51597`); cleared faults that stay cleared (`TILLR-164`, `cede12d3`); alert counts that reset after a no-change settlement (`TILLR-168`, `ce7e3575`); resolved triage failures that no longer wake a session (`TILLR-172`, `18081b16`); review-seat quota windows (`TILLR-177`, `4b377034`); current workflow defaults for old requests (`TILLR-248`, `607f798d`); split calls that count only substantive refusals (`TILLR-255`, `ebf9e2f7`); conflict answers kept through a tooling obstacle (`TILLR-257`, `bb340a4e`); stale heavy repairs that close themselves (`TILLR-288`, `4159030f`); design documents newer than a candidate's base (`TILLR-313`, `2527692b`); and remote-sync repairs bound to the staged base (`TILLR-351`, `eba89cf9`).
- **Constant-time critical paths.** The [complexity design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/constant-time-critical-paths.md) is `stage: BUILT`; `ct0` through `ct6` shipped active-set projections and indexes, bounded filesystem and Git walks, keyset paging, and the fast query-plan plus heavy scale-invariance guards.
- **Fast-path landing and batch-audit foundations.** The [design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/fast-path-landing-and-batch-code-audit.md) is `stage: BUILT`: `fp-1` regenerator settings, `fp-2` soft disjoint dispatch, `fp-3` the routine single-worker path, `fp-4` the detached ten-commit audit, and `fp-5` land-time regeneration through the drain are shipped.
- **Remaining state-machine migrations.** The [remaining-migrations brief](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-remaining-migrations.md) is `stage: BUILT`; the generated route owners and policy bindings are tree-audited, while the repository's liveness check remains the regression guard.
- **Live hold reasons beside statusline queue counts.** From the [statusline hold-reasons design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statusline-queue-hold-reasons.md), `slh1` and `slh2` shipped indexed queue-hold classification in `tools/tillr-drain/readiness` and `holdrules.BaseReason`, plus runnable, held, and grouped hold-reason reporting in `tillr-view statusline` text and `--json`. The design's five-bucket text is decided and not built; it belongs to Milestone 5.
- **Warm lane pool retirement.** The warm slot pool and warm-pool-only placement/configuration paths are retired; per-item staging, detached proof slots, and bounded worktree GC remain the only supported lane lifecycle.
- **WAL checkpoint fences, preserved-lane recovery, and historical stop labels.** Released pass read fences sooner, batched local hold reads, retried race-only checkpoint misses with fair checkpoint fences, labeled prior repeated stops as historical in `tillr-view`, recovered preserved lanes after trunk repair, released retry-owned item blocks and proven dependency waits, preserved busy silent processes, and reused applicable `no-split` decisions.
- **Deduplication, conflict-answer guards, and worktree eviction.** Auto-released resolved tooling-defect waits, settled `conflict-answer` without ping-pong and bounded orphan restarts, excluded `no-split` churn after answered design runs, deduplicated heavy-red attribution and per-SHA trunk fixers with acquittal release, returned ephemeral tooling obstacles to workers without filing blocking defects, and evicted idle worktrees largest-first.
- **Core drain reliability and consumer-bug fixes.** Closed retry circuit-breaker bypasses, settled `no_change` landing calls, reclaimed ghost worker berths safely, replaced `release-mode` with `tillr-drain cutoff`, refreshed trunk obstacle retries and replay-memo bypasses, rejected failed judge endings before landing, preserved partial token/cost usage on reclaimed runs and bounded worktree registry waits, stopped canceled sweep CPU spins and dead keeper PID waits, reconciled failed final lands against committed receipts and closed `stage-failed` claims, coordinated offer checks with heavy gates, carried current judge findings without stale refusal accumulation, classified post-gate Claude quota refusals, and restaged graduation landing conflicts.
- **AGY drain, root-roadmap sync, and tmpfs fixes.** Registered worktrees with `--no-checkout` outside the registry lock with a 2m wait, removed stale `auto_revert` warnings from `tillr doctor`, wrote `brief-kind` (`bespoke`) for compaction scouts, passed `--max-idle-timeout` (`15m` default) to `tillr-run exec` for AGY, resumed `conversation_id` and preserved all turn envelopes in `run-agy` ending-guard nudges, included tracked `[sync] roadmaps` in `ReadSyncDocuments` for block retirement, restricted `owner_answer.go` `git archive` to `*.md`, treated a missing `config/tillr/loops` directory as empty in `loops.LoadDir`, staged only diffed tracked paths in `SnapshotWork` instead of full-tree `git add -u -- .`, derived `--root` from `.tillr/state.db` in `tillr-watch` when omitted in a git repository, and allowed `$TILLR_OUTPUT_DIR` and declared stage inputs in `brief-template-non-landing.md`.
- **Four-document project spine and canonical roadmap move.** Adopted `docs/charter.md`, `docs/operating-principles.md`, `docs/glossary.md`, and the `AGENTS.md` `Docs:` pointer, and moved the primary roadmap to `docs/roadmap.md`.

These landed on `main` on 2026-12-16. The references under [`docs/reference/`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/) describe how they work.

- **Typed node ending contracts.** Workflow agent nodes declare a typed ending contract, enforced on the Pi, Claude Code and AGY harnesses.
- **Embedded support archive.** Workflows, shims and backend adapters are embedded in the binaries and self-extract into a versioned cache, so a live binary upgrade does not need a launch-time mount.
- **Read-only trace backtest.** `tillr-trace backtest` replays a historical workflow node without mutating the item, store or trunk. Blinded judging remains under Stage 3.
- **Seatbench backtest absorption.** `tillr-trace` now includes `tillr-trace yardstick` (paired-comparison v1 evaluator), multi-harness execution (`pi`, `claude`, `codex`, `agy`) with `0700`/`0600` dereferenced temp-`HOME` credential staging/scrubbing and `tokenbadger run-summary` accounting, Tier 1 (`strict_e2e`) and Tier 2 (`adaptable_unit` with one-shot adaptation guardrails) Union-of-Tests cross-grading, per-cell `tillr-gate`, and paired `(work, judge)` loop-cost summaries.
- **Observatory `/trace` dense layout.** A craft-floor header, merged run bar, timeline strip and one-row-per-turn table.
- **Consumer fixes.** The install root falls back to the per-user share directory. `tillr doctor --profile` resolves a user profile. Legacy `trunk-replay-unknown` alarms clear on a green `after-merge` proof. A judge that already verified the landed tree skips the redundant post-gate review. Hung gate subprocesses are bounded and their process groups reaped. A `build`/`design` ping-pong breaker reports `design-churn`. Split-call triggers on high-attempt items under 1200 lines. A stale definition conflict clears when sync-design sees `DECIDED`. Loop directories are created before writes.
- **Urgent drain, item, and trace fixes.** `tillr-drain dispatch-scope` adds explicit pool controls (`--only`, `--requests`, `--sources`, `--safety-repairs`, `--deps`, `--splits`, `--followups`, and `loop --dispatch-scope`). Steady-state loop CPU and read churn are reduced by caching lane counts and skipping redundant worktree scans. `tillr-trace` filters shell builtins and assignments from the `bash-shim` `DEBUG` trap. Synthetic non-running `-restart` runs no longer consume ordinary pool capacity. Unread-report restarts on design workflow nodes are capped. Read-only `no_commit` complete-item declines hold immediately without identical retries. `tillr-item sync` suppresses overlapping companion-plan tasks while unfinished roadmap items cover the same design. `tillr-drain` `main_test` dispatches `TILLR_DRAIN_EXEC_LOOP_ADAPTER` to `loop.Main`, preventing recursive `fixer-gate --help` test-binary forks. `-restart` staging inherits the pinned `base_sha` from prior runs and defers destructive worktree resets until staging validation succeeds. Interrupted examination leases are reaped on restart and FIFO gate order is preserved across candidates. Idle dirty worktrees left by interrupted (`exit -1`) runs with no live worker auto-recover instead of wedging on `lane-holds-uncommitted-work`. `--max-concurrent-gates` is enforced strictly across gate-recovery and adopted examination leases. Design `OBSTACLE: owner` / `NEXT-ACTOR: owner` escalations transition `waiting_on.waiter` to `owner` and fenced `docs/design/*.md` / `*-plan.md` edits are accepted in owner-question commits. Closed or terminal items reap pending examination leases and skip or cancel gating so `--max-concurrent-gates` is not wasted. The `git` lane shim shell wrapper is replaced with a compiled multi-call dispatch in `tillr-run` to eliminate per-call latency in test suites.

## Consumer follow-up by wave

On 2026-12-15, the consumer review grouped 157 outstanding reports by primary outcome.
The numbers below count reports, not distinct bugs or new work items. Use the existing
wave entries for implementation. A manual recovery or an answer to a question does not
by itself establish that the product handles the case.

| Wave | Reports | What remains to verify |
| --- | ---: | --- |
| 2 · Resource limits | 11 | Measure idle CPU and disk reads separately from cold relay starts, checkpoint delays and concurrent builds. Compare elapsed time with CPU before attributing slow checks to the gate. Keep storage caps and cold-build failures visible. |
| 2 · Launch ownership | 10 | Protect verifier briefs and scratch from allocation through the last writer and verdict reader. Test a runner between staging and registration against a genuinely abandoned launch. Reclaim orphans without discarding preserved work or charging capacity twice. |
| 2 · Scope and conflict recovery | 19 | Recheck scope before resuming older express runs. Show the current designer, answer and reviewed revision together. Keep new objections separate from history, detect repeated answers and offer retry only to the actor who can move the item. |
| 2 · Proof and settlement | 15 | Recheck changed gate rules, quarantine only named tests and account for every split child. Keep reader results through restart. Distinguish a running commit hook from a stall. Clear recovered directory alarms without treating manual delivery as an automated verdict. |
| 2 · Adapter and judge evidence | 15 | Separate malformed verdicts, missing footers and quota refusals. Preserve timeout usage, distinguish unknown cost from zero and validate the promised evaluator method and criteria. |
| 2 · Shell and command behavior | 7 | Test read-only Git operations, targeted package tests, native shell tracing and wrapper overhead. Give missing input and an already empty queue an explicit outcome. |
| 2 · Alerting and visibility | 15 | Check status from a subdirectory, inspector compatibility, current logs, leased capacity and pending restarts. Deliver actionable notices to the correct session without alarming on intentional waits. |
| 2 · Intake and sync | 9 | Preserve configured roadmap paths, avoid duplicate items after graduation and reconcile simultaneous idea edits without a retry loop. |
| 3 · External workflow contracts | 16 | Test packaged workflows in a plain directory without replacing untracked files. Verify custom output roots, large inputs, approval pauses and cached results. A skipped stage must still supply the artifacts its successors need. |
| 3 · Audits and briefs | 5 | Turn recurring findings into small reproducible cases. Keep task and report formats consistent. Escalate a repeated finding even when the total number of findings falls. |
| 5 · Runtime and release | 10 | Check standalone adapters, model routing, workspace copies, package size and release readiness. Verify native execution separately from support for running the drain. Confirm which repository-relative Pi inputs `matt-pi` preserves or replaces before changing the current consumers. |
| 5 · Operator commands | 10 | Exercise initialization, structured item input and output, reopening work, watch help, event limits, quiet output and recovery hints on a fresh checkout. |
| 5 · Dependency review | 15 | Review the twelve Go module updates for SQLite, TOML and `x/sys` together for version consistency. Check the three web updates for Vite, Vitest and React Query against the bundled UI. Verify each proposed change is still applicable before merging. |

## Consumer feedback: bottleneck recovery and spend

Three consumer reports cover unattended drains. The first is bottleneck recovery: gates stalling,
trunk repair waiting, and retries that repeat. The second and third are spend audits that found
most recorded cost went to items that never landed, and that review seats repeated work. Each gap
below is stated in engineering terms with what already covers it. "Not covered" means no design
or queue entry names the behavior. The owner decides which gaps become work.

### Bottleneck recovery

- **Free-space pacing for gates.** Concurrent heavy gates can fill the shared temporary filesystem,
  and the out-of-space failures then stall trunk repair across lanes. Partly covered by
  [tiered scratch placement](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tiered-scratch-placement-and-worktree-gc.md) and the
  [workspace tmpfs scratch layout](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/workspace-tmpfs-scratch.md). Not covered: a free-space
  check before a heavy gate starts, pacing of concurrent gates below a free-space floor, and a
  configurable gate temporary directory.

- **Hung gate timeout and cleanup.** A test process that makes no CPU progress for tens of minutes
  can hold gigabytes of temporary space and block the trunk proof until an operator intervenes.
  Partly covered by [process slot bounds and run reaping](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/process-slot-bounds-and-run-reaping.md)
  and the finite, 45-minute default worker wall timeout (`qb7` in the
  [quota-burn controls](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls.md), amended by [Operating ruling 0.4](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#04-no-arbitrary-short-timeouts)). Shipped: hung gate subprocesses are bounded and their process groups reaped. Not covered: a gate-specific
  zero-CPU-progress timeout, a stack dump written to the gate log before the kill, and cleanup of the
  gate's temporary directory afterwards.

- **Trunk-repair preemption while the green ref is red.** While the green trunk ref is red,
  speculative heavy-tree runs compete with the repair for CPU and temporary space. Not covered: pausing
  speculative runs while the ref is red. [Trunk repair on a moving trunk](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/trunk-repair-on-moving-trunk.md)
  defines repair semantics and does not cover this.

- **Cost-weighted retry breaker for review and plan loops.** Review and plan attempts cost far more
  than build attempts, and some items reach double-digit attempts without converging. Partly covered:
  the per-item attempt and token breaker (`qb8`). Not covered: weighting attempts by cost, and parking
  an item with a blocker summary after a set number of consecutive review rejections.

### Spend

- **Judge reuse for post-gate landing review.** A post-gate landing review re-reads a diff that the
  judge already approved, with no change between them. The git-lean charter already skips the
  post-gate loop. Not covered for other charters: reusing a fresh judge pass on the same tree. Decided
  by [`OQ-PCV3`](#open-decisions-that-block-entries) (row 2), bounded by
  [tillr review rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md). `qb7` and `qb8` are built. A judge that already verified the landed tree now skips the redundant post-gate review (shipped); the reuse question in [`OQ-PCV3`](#open-decisions-that-block-entries) stays open.

- **Partial usage on reclaimed or timed-out runs.** A run reclaimed at its lease limit records zero
  cost, which hides provider spend already consumed. Not covered: recording the partial usage. Unknown
  cost must stay distinct from zero, as the adapter and judge evidence rules already require.

- **Judge blockers carried into a gate-cause rerun.** When a run returns with only a gate failure,
  the next brief drops the judge's outstanding blockers, and the same objection repeats in the next
  cycle. Not covered by any design. Scope: the brief carries both the gate output and the outstanding
  judge blockers.

- **Per-model and per-seat spend on the Observatory trace.** The trace page should show each model's
  and each seat's share of price, tokens and work. Not covered: the pages show usage and no dollar
  prices, per [usage without dollar prices](reference/observatory-redesign.md#usage-without-dollar-prices).
  Picking it up means settling price derivation, as the [Icebox](#icebox) entry describes. **Shipped:** the Observatory `/trace` page has a dense craft-floor layout. Dollar prices remain open.

### Newly filed consumer requests

Four requests were filed after the reports above. Their stored bodies are empty, so each entry
states the request as its title gives it. The owner has not yet ruled on scope for any of them.

- **Memoized base-replay verdicts and fast-fail for no-op and fence candidates.** Reuse a base-replay
  verdict across lanes, and reject no-op or fence-only candidates before review spends a reviewer run.
- **Bounded post-gate reviewer runs.** Cap post-gate reviewer runs in time. Loop output directory creation before reader spawn has shipped.
- **Land metadata, obstacle schema, and partial spend.** Normalize land metadata limits, make the
  required fields of the obstacle schema explicit, and record partial spend for runs reclaimed on a
  lease or silent on their stream instead of recording zero.

## Open decisions that block entries

Each question is stated, with its options and leaning, in the design document that owns it. This
list orders the open owner decisions by the [ordering basis](#ordering-basis): a decision that
blocks a defect or a loop comes first, then decisions that block build work. Settled questions
are not listed.

| # | Open question (owner decides) | Options | Source design | Blocks |
| :--- | :--- | :--- | :--- | :--- |
| 1 | **How a fresh clone gets its first proved commit.** Which proved-commit source the build uses before the first full-suite pass. | A: accept an unproved commit when no proved one exists. B: the first full-suite pass creates the ref. C: publish the ref with the repository. | Unfiled; the [build-commit reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-build-commit.md) describes the ref | Substrate work (clone must build and test) |
| 2 | **OQ-PCV3: What post-gate LLM review runs on an in-envelope `fast` candidate that passes pre-gate.** | A: none, narrowing [`OQ-RJ2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#OQ-RJ2). B: one slim diff check. | [Proportionate ceremony and drain velocity](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md#OQ-PCV3) | Post-gate review reuse and spend work in [consumer feedback](#consumer-feedback-bottleneck-recovery-and-spend) |
| 3 | **Routing self-loops and terminal hijacks: which prevention mechanism.** Three incidents share one shape: state transitions in scattered if and switch statements, with no static progress witness and no terminal-immutability check. The owner brief is in the tillr store (`tillr-view audits`). | A: migrate routing state machines to declarative `.sm` specs, checked against the [liveness checks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/statemap-liveness.md). B: add a runtime progress-witness wrapper first. C: limit enforcement to SQLite terminal triggers. | Owner brief in the tillr store | Routing self-loop fixes, which have no design yet |
| 4 | **OQ-PD2: Is `PROVISIONAL` a status-line marker under `stage: DESIGN`, or a new stage?** | A: status-line marker, added locally first. B: new stage in `.vantage.toml`, if the design-doc skill adopts provisional documents. | [Provisional design documents](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD2) | Provisional-design rollout ([`OQ-PD1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD1) and [`OQ-PD4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD4) were settled 2026-12-07) |
| 5 | **OQ-PD3: When does Step 2 of a provisional design run after Step 1 lands.** | A: auto-queue Step 2 at ordinary priority (default), with `--provisional-only` for B. B: hold Step 2 for the owner. | [Provisional design documents](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/provisional-design-docs.md#OQ-PD3) | Provisional-design rollout |
| 6 | **OQ-AMR1: Opt-in attempt-based cascade on `build` failures, narrowing [`OQ-JL5`](reference/tillr-judge-and-lifecycle.md#OQ-JL5).** | A: yes, opt-in and bounded, triggered by the real gate verdict. B: no cascade. | [Adaptive model routing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation.md#OQ-AMR1) | Attempt-based builder cascade in its [companion plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation-plan.md) |
| 7 | **OQ-AMR2: Should `seat_fallbacks` stay quota-only, or allow opt-in health-aware degradation.** | A: quota-only, per [`D-JL24`](reference/tillr-judge-and-lifecycle.md#415-no-automatic-move-to-another-model-d-jl24-to-d-jl27). B: opt-in health-aware degradation on provider outages. | [Adaptive model routing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation.md#OQ-AMR2) | Health-aware per-seat failover |
| 8 | **OQ-AMR3: On quota reopen, should a warm returned worker session finish its revision turn before switching back.** | A: switch back at once, per [`OQ-QPS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-quota-profile-switching.md#OQ-QPS2). B: finish the warm revision turn first. | [Adaptive model routing](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/adaptive-model-routing-and-cache-preservation.md#OQ-AMR3) | Cache-warmth stickiness on quota reopen |
| 9 | **OQ-TWEFR1: Handling a new matching instance on an alert settled `external-fix`.** | A: keep settlement single-instance. B: add a bounded `--until` window. C: keep watch reopening intact and suppress only autonomous LLM triage re-dispatch. | [External-fix reopen](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/external-fix-reopen.md#OQ-TWEFR1) | [§8 watching and alerts](#8-watching-and-alerts) external-fix behavior |
| 10 | **OQ-PT7: Is a planned build's plan committed as a document, or kept with its run.** | A: the item's page only; the runtime piece proposal records one attempt. B: commit the plan as a document. | [Planning node and model tiering](design/tillr-planning-node-model-tiering.md#OQ-PT7) | Stage `BUILT` and task `t2` of its companion plan; waits on a planned item with pieces landing; the storage choice no longer blocks it ([`D-TS12`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-storage.md#D-TS12)) |
| 11 | **[`OQ-DSP1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md#OQ-DSP1) and [`OQ-DSP2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md#OQ-DSP2): Held subscription profile models and reserve behavior.** | See the questions in the source. | [Seat profiles](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-seat-profiles.md#OQ-DSP1) | Held subscription profile |
| 12 | **[`OQ-GW1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW1) to [`OQ-GW3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW3): Watcher command name, whether a rule may run a probe, and where episodes live.** | See the questions in the source. | [General agent watch](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/general-agent-watch.md#OQ-GW1) | Later slices of the general agent watch |
| 13 | **[`OQ-HI1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/installing-tillr-outside-yolo.md#OQ-HI1) to [`OQ-HI3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/installing-tillr-outside-yolo.md#OQ-HI3): Public release and Homebrew publication, `tillr-pi` prebuilt packages, and macOS bottles.** | See the questions in the source. | [Installing tillr outside yolo](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/installing-tillr-outside-yolo.md#OQ-HI1) | Slices 2 to 5 of the install work |
| 14 | **Which recorded designer decisions the owner keeps, overturns or reopens.** | Keep, overturn or reopen, per decision. | [Decision provenance review](https://github.com/mschulkind-oss/tillr/blob/main/docs/tillr/decision-provenance-review.md) | Nothing held; an overturned decision reopens the design that rests on it |
| 15 | **[`OQ-HRS1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/headless-roadmap-sync.md#OQ-HRS1) to [`OQ-HRS2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/headless-roadmap-sync.md#OQ-HRS2): Deterministic or LLM formatting in `roadmap-sync`, and rebase-retry or wait on push conflicts.** | See the questions in the source. | [Headless roadmap sync](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/headless-roadmap-sync.md#OQ-HRS1) | [Headless event-driven roadmap-sync mode](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/headless-roadmap-sync.md) |
| 16 | **Queue rescue release from the [Icebox](#icebox).** [`OQ-QR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#OQ-QR1) to [`OQ-QR3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#OQ-QR3) are settled (2026-12-02). | Owner decides whether to release it. | [Queue rescue](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-rescue.md#decision-ledger) | The owner's step, not a design question |
| 17 | **[`OQ-PFR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/partial-delivery-and-forward-progress-ratchets.md#OQ-PFR1) to [`OQ-PFR7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/partial-delivery-and-forward-progress-ratchets.md#OQ-PFR7): Scope of `accept-partial`, non-blocking re-review follow-ups, repeat size check after `no-split`, banking at the retry breaker, non-test heavy-red forward fix or quarantine, donor carry-over after amendments, and receipt reuse across conflict fixes.** | See the questions in the source. | [Partial delivery and forward-progress ratchets](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/partial-delivery-and-forward-progress-ratchets.md#OQ-PFR1) | All ratchet mechanisms except the roll ratchet |
| 18 | **[`OQ-KR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/known-red-ledger.md#OQ-KR1) and [`OQ-KR2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/known-red-ledger.md#OQ-KR2): Authoritative storage home for the unified Known-Red ledger, and whether a repo policy toggle may allow related candidates to ship past a still-failing regression.** | See the questions in the source. | [Known-Red ledger](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/known-red-ledger.md#OQ-KR1) | Unifying disabled tests and known-red trunk checks on top of test-runner adapters |

[`OQ-QB5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls.md#OQ-QB5) is settled (2026-12-07), amended only for the 45-minute worker timeout by the 2026-12-18 no-short-timeout ruling, and is not listed. Its build tasks `qb7` and `qb8` are built.

## Open Owner Decisions (`OQ-*`)

Each unresolved owner-decision conflict listed here is recorded as an `OQ-*` in the design that owns it. Each row below names the owning design and the decision to make.

| Work | Conflicts with | Owning design | Question |
| :--- | :--- | :--- | :--- |
| Skip `S12` on single-file sync-design items | `D-SP4` | [Item split](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#OQ-SP4) | [`OQ-SP4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#OQ-SP4) |
| Count only substantive refusals for `S12` | `D-SP11`, `D-SP4` | [Item split](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#OQ-SP5) | [`OQ-SP5`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#OQ-SP5) |
| Suppress repeat `S1` after `no-split` | `D-SP15` | [Item split](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#OQ-SP7) | [`OQ-SP7`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-item-split.md#OQ-SP7) |
| Conflict-answer check artifact across rebase | [`OQ-RJ4`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#OQ-RJ4) | [Review rules](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-review-rules.md#OQ-RJ4) | Existing owner ruling; no new question |
| Pi fork removal path | [`OQ-BMLT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/blocking-mcp-landing-tool.md#OQ-BMLT1) to [`OQ-BMLT3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/blocking-mcp-landing-tool.md#OQ-BMLT3) | [Blocking MCP landing tool](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/blocking-mcp-landing-tool.md#OQ-BMLT1) | Existing questions, still open |
| Stale donor on trunk update | `D-SP6` | [Invalidate stale donor](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/invalidate-stale-donor-on-trunk-update.md#R-ISD1) | Narrowed by `R-ISD1`; no new question |
| Planner read transaction split | `D-SCR1` | [Store checkpoint restart](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/store-checkpoint-restart.md#OQ-SCR1) | [`OQ-SCR1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/store-checkpoint-restart.md#OQ-SCR1) |
| `cal3` verification-only commit and hook-enforced check-in | `cal3` hook adapters | [Composable audit loops](reference/composable-audit-loops.md#OQ-CAL1) | [`OQ-CAL1`](reference/composable-audit-loops.md#OQ-CAL1) |
| Trunk replay deadline and timeout policy | Gate rule against deadlines that kill working checks | [Gate](reference/gate.md#OQ-GT1) | [`OQ-GT1`](reference/gate.md#OQ-GT1) |

## Resolved: Drain quota-burn and scope controls

The owner's 2026-12-07 top priority followed a scoped drain burning 124.1M tokens across two five-hour quota wipes to land 3 items. The controls are now built and retained as operating/reference history rather than active roadmap work.

1. [Drain quota-burn and scope controls - intake leaks, lane accounting, `design` waste, and retry/silence churn (Issues 1–4)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls.md) ([retired build plan](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls-plan.md), `qb1` through `qb8`) - shipped scope admission, live-lease caps, design-seat bounds, finite run ceilings, and retry/liveness guards.

2. [Built `agy` quota exhaustion and reset-window pausing (Issue 5)](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/drain-quota-burn-and-scope-controls.md#7-built-agy-quota-detection-and-window-pausing) - the parser now extracts `"Individual quota reached … Resets in …"`, and the drain records backend windows and bounded probe recovery.

3. [Proportionate ceremony without upfront judges, and the velocity levers behind it](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md) ([plan seed](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity-plan.md)): matches workflow and post-gate review ceremony to work size (`fast`, `standard`, `design`) with worker self-escalation and a zero-LLM Go diff-envelope guardrail, paired with mechanical `pack-sync` auto-repair, sub-60s pre-gate enforcement, disjoint-module admission scheduling, and `0001-scale-1` through `0001-scale-3` store scale (worktree reclamation already landed in `5ee7a7ee`). Waiting on owner ruling [`OQ-PCV3`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/proportionate-ceremony-and-drain-velocity.md#OQ-PCV3) (`D-PCV1`, `D-PCV2`, `D-PCV4`, `D-PCV5` settled 2026-12-09).

4. **Direct-execution parity (zero unnecessary ceremony)** ([operating ruling 3.7](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony)): make work inside `tillr-drain` run as directly and fast as an isolated subagent worker - skip redundant `filing-read` scout passes on already-scoped items, auto-release sticky `tooling-defect` blocks once trunk recovers, and cancel stale-base gate supervisors when trunk moves past a broken base.

5. **Time Goodput, decentralized AIMD lane controller, and warm-cache pre-pause compaction** ([operating ruling 3.8](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction)): instrument 4-bucket Time Goodput, `gate_queue_wait_ms`, `wall/cpu` stretch, and 5-minute prompt-cache TTL miss tracking on `tillr-view running --json` (feeding the `dotfiles` footer); add cache-TTL-aware keep-warm priority to the gate semaphore; add a zero-coordination per-jail AIMD lane controller (`wall/cpu` stretch + cgroup PSI + cache-TTL margin); and emit a cheap warm-cache compaction or structured resume brief whenever a lane is about to pause past the 5-minute prompt-cache TTL.

## Reference

### Wave 2 Consumer Reliability & Bug Index

The former Wave 2 index is grouped by theme. The original case labels are preserved in these tables:

- [Milestone 1](#reliability-campaign-cases-milestone-1)
- [Milestone 2](#reliability-campaign-cases-milestone-2)
- [Milestone 4](#reliability-campaign-cases-milestone-4)
- [Milestone 5](#reliability-campaign-cases-milestone-5)
- [Milestone 6](#reliability-campaign-cases-milestone-6)
- [Milestone 7](#reliability-campaign-cases-milestone-7)
- [Milestone 8](#reliability-campaign-cases-milestone-8)
- [Milestone 9](#reliability-campaign-cases-milestone-9)
- [Milestone 10](#reliability-campaign-cases-milestone-10)

<a id="wave-5-longer-horizon-enhancements-index"></a>

The former Wave 5 optimization, token-efficiency, release, and architecture work is now grouped with the milestone it supports.

- [Milestone 1](#longer-horizon-follow-ups-milestone-1)
- [Milestone 4](#longer-horizon-follow-ups-milestone-4)
- [Milestone 5](#longer-horizon-follow-ups-milestone-5)
- [Milestone 7](#longer-horizon-follow-ups-milestone-7)
- [Milestone 8](#longer-horizon-follow-ups-milestone-8)
- [Milestone 9](#longer-horizon-follow-ups-milestone-9)
- [Milestone 10](#longer-horizon-follow-ups-milestone-10)

<a id="milestone-2--true-drain-stability--throughput-parity"></a>

The former drain stability and throughput milestone spans Milestones 2–9.

<a id="wave-5-general-optimization-release--advanced-workflow-backlog"></a>

## Icebox

Wanted, not now, by the owner's call. Picking one up means giving it a place above.

- **Fetching pending design comments from a Vantage server.** A server poller, its quiet window
  per document and its settings are outside
  [the review comments reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-review-comments.md#OQ-RC4).

- **Prices on the observatory.** The pages show usage and never a price
  ([usage without dollar prices](reference/observatory-redesign.md#usage-without-dollar-prices)).
  Picking it up means settling how a price is derived per backend, including a subscription that
  is not billed per run, cached tokens, and models whose price changes.

- **The `muse` run adapter** ([reference](reference/tillr-muse-backend.md#adapter-contract-and-write-boundary)).
  The adapter stays in the tree and no backend policy names it. Picking it up means naming it in a
  policy and running its live sandbox canary.

- **AutoQA, tillr's exploratory testing of itself** ([design](design/tillr-autoqa.md)). No
  AutoQA code exists. Its question, [`OQ-AQ2`](design/tillr-autoqa.md#OQ-AQ2), is blocked until
  the design is picked up, and so are
  [`OQ-FQ7`](design/tillr-autoqa.md#OQ-FQ7) and
  [`OQ-FQ8`](design/tillr-autoqa.md#OQ-FQ8).

- **The goal monitor** ([design](design/tillr-goal-monitor.md)): a goal as a recurring item
  whose criteria are a property of the system. Nothing is built. Picking it up means a use for a
  scheduled check-in, ruling [`OQ-GM1`](design/tillr-goal-monitor.md#OQ-GM1) and
  [`OQ-GM2`](design/tillr-goal-monitor.md#OQ-GM2), and building the remaining `st4` recurrence
  slice of [scheduled tasks](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/scheduled-tasks.md) first.

- **Several backends for one seat, and spillover from a capped backend**
  ([`OQ-LD2`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-live-drain-config.md#OQ-LD2)). A seat runs on one backend and
  nothing moves work to another by itself; an operator switches the policy. Picking it up means a
  small design that says whether work waits on a capped backend or spills to another, ruled
  before it is built.

- **A repository can declare shared install paths that lane workers may not write**
  ([reference](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-shared-install-paths.md)). Built under designer's decision
  [`D-SIP1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/tillr-shared-install-paths.md#D-SIP1) (which the owner may overturn) and
  listed here without setting roadmap order: `.tillr.toml` `[lanes] protected_paths`
  (`lanes.protected_paths`) resolves per run into read-only `config.env` (`TILLR_PROTECTED_PATHS`)
  so the `install`, `cp`, `mv`, `ln`, `rm`, and `truncate` lane shims refuse writes to declared
  shared directories naming the setting, while per-run Linux mount confinement
  ([`tillr-lane-shims.md`](reference/tillr-lane-shims.md#OQ-LS3), `LaneConfinement`)
  is directed by `D-SIP1` to bind-mount the same resolved `[lanes] protected_paths` entries
  read-only (not yet wired into `laneMountOps`).

- **Quint-to-Veil (Lean 4) inductive protocol proofs.** Once Milestone 3 DST and Quint multi-actor model checking plus SQLite `events` trace validation are established, project the highest-risk Quint protocol specs into Lean 4 via `quint/lean` (Veil) only if unbounded inductive proofs are needed beyond finite model checking and simulation.

- **Compacted designer handoff and design-to-build lineage.** At the end of a design run, compact the designer session into one small, warm handoff artifact that carries the settled decisions, the open questions and the file pointers a builder needs. It sits between cold-start file re-hunting and resuming a full session whose cache has expired. Link each build item to the design item it came from, so [`conflict-answer`](reference/tillr-conflict-answer-check.md) can inherit that handoff together with the builder's `conflict.json` and diff, without the design-to-build item-ID boundary blocking it. Picking it up means a small paired replay of cold start, expired-cache resume and the compacted handoff on the same items, and a ruling on the result before the handoff is wired into default workflows.

## What this page does not cover

- **What is built.** The references under [`docs/reference/`](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/) and each module's
  README describe it; [the design status table](tillr/design-status.md) lists every design.
- **Which item runs next.** That is the queue's answer, from `tillr-view waiting`.
