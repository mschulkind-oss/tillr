---
title: "Eight rules that let the drain run unattended"
status: accepted
stage: DECIDED
tags: [tillr, drain, gate, landing, lanes, design]
summary: "Eight structural gaps stop the drain from running a night alone. Each gets one rule, a mechanism that enforces it, and a permanent scenario that fails if the gap returns; a post-merge regression is repaired forward, never auto-reverted."
next: "Run and verify the unattended night of Section 8; the companion plan (unattended-drain-plan.md) tasks are built or cancelled on main (including t1, which is superseded by the 2026-12-22 fix-forward ruling)."
depends-on:
  - landing-principles.md
  - ../reference/gate.md
  - tillr-watch.md
vantage:
  status-chip: true
---

# Eight rules that let the drain run unattended

**Status:** The owner ruled all four questions on 2026-11-21 ([the ledger](#14-decision-ledger)).
Audited against `main` on 2026-12-16: all eight rules' core mechanisms are built on `main` - Rule 1's
`lane_gate_selects` plumbing ([`OQ-UD1`](#OQ-UD1), reconciled by the designer with the owner's later
2026-12-03 `pre_gate_budget_ms` dividing-line ruling in
[Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)
and 2026-12-09 [Section 3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony)),
Rule 2's fix-forward repair policy (`D-UD1`, amended 2026-12-22 by
[landing principle 17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking)), Rule 3's `outside_inputs`/`tier: live` schema and fork-package scoping
([`D-UD2`](#D-UD2), [`D-UD3`](#D-UD3); see ledger), Rule 4's `--max-agents` (`--lanes` alias)
running-agent limit with `ItemWorktrees: true` and disk-only worktree budgeting
([`OQ-UD2`](#OQ-UD2)), Rule 5 (`D-UD4`), Rule 6's incident-class scenario suite and
scenario-admitted binary rolling (`D-UD5`, `D-UD6`), Rule 7 ([`OQ-UD4`](#OQ-UD4), `D-UD7`,
`D-UD9`, `D-UD11`), and Rule 8's seven alert rows and three producers ([`D-UD10`](#D-UD10)).
`stage: DECIDED` is retained while [`unattended-drain-plan.md`](./unattended-drain-plan.md)
cancels `t4`, `t5`, and `t8`, records `t1` as superseded by the fix-forward ruling, and until the unattended night of [Section 8](#8-what-done-looks-like)
is verified.

> **In short.** An unattended drain fails in eight ways, not in dozens. It lets a change to its own
> code land before that code's tests run, and then depends on a repair path, an operator and a
> subscription that can each stop. Close those eight gaps by mechanism and each incident loses the
> condition it needs.

**Why it matters.** Measured over one unattended night of about ten hours: 53 landings, of which 49
changed the drain itself; six landings named as the first red commit; five loop exits; more than
thirty holds released by hand; and no proved-green trunk for nine hours.

**The shape.** Eight rules, each with one enforcing mechanism, and one scenario suite that holds a
named scenario for every incident class. A drain build runs the live queue only after that suite
passes.

**Cost.** A change to a within-budget `tools/tillr*` module or `tools/gate/` waits for its own test
suite before landing (bounded by `pre_gate_budget_ms`), while over-budget whole-module suites defer
to post-merge trunk proof under budget pressure. Lanes stop being a fixed count.

**Start at [Section 5](#5-the-eight-gaps)**: the diagnosis. The rules fall out of it.

**Needs your ruling:** None; the designer's decisions (`D-UD1` through `D-UD12`) in [the ledger](#14-decision-ledger) are
the owner's to overturn.

**Reads with:** [`landing-principles.md`](./landing-principles.md) (the settled rulings these rules
extend), [the gate reference](../reference/gate.md#the-trunk-fixers-gate) (the fixer's gate),
[`tillr-watch.md`](./tillr-watch.md) (the alerting design rule 8 needs),
[an oversized item lands in parts](./tillr-item-split.md) (items that do not finish).

---

## 1. Scope

This covers what the drain must do to run with no operator and no owner present. It does not cover:

- the design of the alerting utility, which [`tillr-watch.md`](./tillr-watch.md) owns;
- file-by-file build steps, which belong to an implementation plan.

## 2. Terms

Each term is used below in exactly this sense.

- **Drain.** The `tillr-drain` loop: one long-running process that takes items from the queue,
  starts workers on them, gates their results and lands them.
- **Item.** One piece of queued work, with words and pass conditions.
- **Fence.** A list of paths an item's worker may change. The owner retired it on 2026-11-19
  ([the vocabulary design](./tillr-vocabulary.md#51-the-work-and-its-statement)); one deny-list
  protecting shared state replaces it.
- **Lane.** A worktree the drain keeps for running one item at a time. An express lane takes only
  items filed as urgent.
- **Worker.** One agent process running one step of one item in a lane.
- **Trunk.** The `main` branch.
- **Lane gate.** The checks a candidate must pass before it lands.
- **Trunk proof.** The full check program, run on the trunk after landings. Also called the rolling
  tier.
- **Green.** The newest trunk commit the trunk proof has passed.
- **Fixer.** An item the drain files by itself to repair a red trunk.
- **Hold.** A state in which an item waits. Every hold names a **mover**: who or what ends it.
- **Operator.** The foreground agent session that watches the drain.
- **Designer.** The seat that writes designs, plans and reviews.
- **Fork.** A patched copy of an upstream tool, kept as a series of patches.
- **Roll.** The loop replacing itself with a newly built drain binary after a landing changes the
  drain's code.
- **Scenario** *(coined here)*. A scripted run of a drain build against a throwaway repository and
  store, with one fault arranged, that asserts what the drain does. It is not a unit test of one
  function and it is not a run of the live queue.

## 3. The measurements the rules are judged by

| Measure | Target |
| :--- | :--- |
| First-red landings whose failing check sits in a module the landing changed | 0 |
| Time from a finished red proof to one filed, deduplicated repair item | one drain settlement |
| Free worker slots while a ready item waits | 0 for longer than 2 minutes |
| Loop exits not asked for by the operator | 0 |
| Items held on the operator for longer than one check-in | 0 |

## 4. The incident classes

Each class is a way an unattended drain stops making progress.
[Section 7](#7-every-incident-class-and-what-stops-it) maps each to its rule.

### 4.1 A red trunk that stays red

A change to the drain's code lands through a lane gate that does not run the drain's suite. The
repair is then refused by a gate that reads checks the repair cannot affect, or abandoned because
the trunk moved, or never filed because a later landing discarded the finished red verdict.

### 4.2 Lanes empty while work waits

An item that cannot run - waiting on a closed backend, faulted, blocked, or behind a roll - keeps a
lane that a ready item needs.

### 4.3 The loop itself stops

An error that belongs to one item, such as a bad ref or an over-long argument list, ends the
process.

### 4.4 An upstream release refuses correct work

A fork rebase is refused by checks whose answers come from outside its tree: an upstream test, a
live credential, a wall-clock limit, or a comparison against the old fork tip.

### 4.5 Work that waited for a person

An item waits for the operator to do something the drain has every fact to do: add a path, release
an item whose blocker landed, read repeated refusals, or file the build of a landed design.

### 4.6 Nobody watching

The operator and the designers share one subscription, so its limit removes both, and an alarm that
is only a log line wakes nobody.

## 5. The eight gaps

1. **The drain's own code lands before its own tests run.** The lane gate is built to finish in
   seconds, so Go test suites run after landing. That is right for a configuration change and wrong
   for the drain's package.
2. **A red trunk loses its repair in the hand-off.** A later landing or an already-running proof
   can make the repair disappear, and a fixer's gate reads checks the fixer cannot affect.
3. **Checks whose answer comes from outside the tree can refuse a candidate.**
4. **A lane is scarce and an item can keep one while nothing runs.**
5. **One item's fault can stop the loop or every other item.**
6. **The drain's fixes are tried for the first time on the live queue.** Nothing rehearses a new
   drain build before it runs the queue, and the roll that installs it costs lane time.
7. **Mechanical remedies wait for a person.**
8. **Noticing depends on someone being awake, and one account going quiet removes everyone.**

## 6. The eight rules

Each rule states the behavior, what happens when it fails, and the evidence an operator reads. The
first tier that can be reached is used: a structure that makes the incident impossible, else a
signal where it happens, else a written procedure.

### 6.1 Rule 1: the drain's code proves its own suites before it lands

Every Go module under `tools/tillr*` and `tools/gate/` declares `lane_gate_selects` on its
`tools/gate/checks/go-test-*.json` check (built in `e328daa5`), so changing a file inside one of
those paths selects that module's whole suite into the lane gate plan (`Registry.Plan` in
[`tools/tillr-gate/registry.go`](../../tools/tillr-gate/registry.go) and `checksFace` in
[`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go)), while changes outside those
paths keep the short gate.

**Refinement by the 2026-12-03 `pre_gate_budget_ms` dividing-line ruling** *(designer's
reconciliation of the owner's 2026-11-21 [OQ-UD1](#OQ-UD1) ruling with the owner's later
2026-12-03 [Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)
and 2026-12-09 [Section 3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony)
rulings; the owner may overturn it)*: under `checkExceedsPreGateBudget` in
[`tools/tillr-gate/policy.go`](../../tools/tillr-gate/policy.go) (`4f32278e`), a
`lane_gate_selects` module suite runs in the pre-merge lane gate only when its resolved
`cpu_budget_ms` in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) is at or
below `test_budgets.pre_gate_budget_ms` (`120000` ms). Today that includes `go-test-gate`
(`40000` ms) and the ten within-budget `tools/tillr*` modules (`go-test-tillr-bridge` via the `"*"`
default `30000` ms, plus `go-test-tillr-cli`, `go-test-tillr-land`, `go-test-tillr-loop`,
`go-test-tillr-roll`, `go-test-tillr-run`, `go-test-tillr-store`, `go-test-tillr-trace`,
`go-test-tillr-view`, and `go-test-tillr-watch`). Over-budget whole-module suites - currently
`go-test-tillr` (`2400000` ms), `go-test-tillr-drain` (`4500000` ms), `go-test-tillr-gate`
(`600000` ms), and `go-test-tillr-item` (`150000` ms; moved over budget in `4f32278e`, `65ea2a24`,
and `a7e35c3e`) - are excluded from pre-merge `lane_gate_selects` plans and run post-merge in
`--heavy-tree`, while within-budget changed packages inside those modules still run pre-merge via
`go-affected` (excluding configured `post_merge_packages` and `post_merge_tests`) and over-budget
suites receive automatic budget-pressure profiling and `slow-check-*` speed-up items
([Load-invariant test budgets and slowness profiling](../reference/load-invariant-test-budgets-and-slowness-profiling.md#pre-gate-budget-dividing-line-pre_gate_budget_ms))
until they fit back under `pre_gate_budget_ms`.

- **Trigger.** The candidate's changed paths matched against `lane_gate_selects` when the check's
  `cpu_budget_ms` does not exceed `test_budgets.pre_gate_budget_ms` in
  [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json).
- **Cost.** Bounded by `pre_gate_budget_ms` (`120000` ms CPU) in the pre-merge lane gate so slow
  multi-minute suites do not stall pre-merge throughput; over-budget whole-module suites run
  post-merge outside the landing lock
  ([principle 3](./landing-principles.md#3-gate-what-will-be-the-tip-once)).
- **Failure.** A red pre-merge suite refuses the candidate like any other check and goes back to
  the worker; a red post-merge suite is repaired by rule 2.
- **What it does not cover.** Two candidates that each pass alone and fail together, and
  over-budget whole-module suites deferred above `pre_gate_budget_ms`. The trunk proof stays for
  both, and rule 2 repairs them.
- **Evidence.** `TestModuleSuiteSelectionInLaneGatePlan` and
  `TestGatePlanChecksFaceIncludesModuleSuiteAndKeepsShortGate` in
  [`tools/tillr-gate/plan_test.go`](../../tools/tillr-gate/plan_test.go), plus
  `TestCheckExceedsPreGateBudgetRepoPolicy` in
  [`tools/tillr-gate/policy_test.go`](../../tools/tillr-gate/policy_test.go).

Owner ruling [OQ-UD1](#OQ-UD1) (2026-11-21) set aside the short-gate target for this class of
change; the owner's later 2026-12-03 ruling
([Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable))
and 2026-12-09 ruling
([Section 3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony))
set `pre_gate_budget_ms` as the pre-merge / post-merge dividing line.

### 6.2 Rule 2: a red trunk is repaired by a fix-forward item that cannot be forgotten

The 2026-12-22 amendment to
[landing principle 17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking)
removed automatic post-gate reverts. A change-caused post-merge regression or an unquarantined
proof failure is repaired forward from the current trunk; historical `drain.revert` events remain
readable only for compatibility with old stores.

1. **The proof files a scoped repair.** A finished red verdict produces one deduplicated
   `fixer-main-*` item for its failure scope, or links an already-open item that covers the same
   check. The repair starts from current trunk, carries the failing evidence, and is gated as
   [the gate reference](../reference/gate.md#the-trunk-fixers-gate) states.
2. **A later landing does not discard the verdict.** Watermarks and repair-item deduplication settle
   the red proof once; a later trunk move cannot erase its obligation.
3. **A log line that says a fixer was filed names the item**; when no item was created because a
   repair is linked, cleared, or judged as something other than a red tree, the record names that
   reason instead.
4. **Every completed proof records the failing check and the repair state.** That record is the
   measurement Rule 1 is judged by and the input Rule 8 observes.

- **Concurrency.** One open repair item per failure scope, with checks shared across matching open
  items rather than duplicated fixers.
- **Evidence.** Time from a finished red verdict to the filed or linked repair item.

### 6.3 Rule 3: only the candidate's tree can refuse a candidate

A check whose result depends on something outside the tree it judges cannot fail a candidate. It
reports, and its report becomes work.

| Outside input | What the check does instead of refusing |
| :--- | :--- |
| An upstream release moved | Files one rebase item per fork and release, as `D-FG3` in [the gate reference](../reference/gate.md#upstream-drift) decides |
| A test needs a live credential | Runs without credentials; a test that then fails is recorded as needing one |
| An upstream test fails at upstream's own tag | Recorded against upstream, with the tag; it does not judge the patches |
| A wall-clock limit inside a suite the repository does not own | As the row above |

**The fork gate judges the patches.** For a fork candidate, the packages tested are those that
differ between the upstream base and the fork head. For a rebase the upstream base is the new tag,
so packages only upstream changed are not run.

- **Failure.** A check that cannot say whether its input is outside the tree says so and is treated
  as not judged ([principle 8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which)).
- **Evidence.** Each check in the registry declares its outside inputs; a check with one never
  appears as the failing check of a refusal.

### 6.4 Rule 4: workers are limited, worktrees are not

The number the owner sets is how many workers run at once. An item in flight has a worktree of its
own for as long as it needs one, and a worktree with no running worker does not count against that
number (owner ruling [OQ-UD2](#OQ-UD2)).

- An item that waits on a closed backend, a fault, a block, a verifier hold or its own gate keeps
  its worktree and frees its worker slot.
- A ready item starts when a worker slot is free. It never waits because another item is held.
- Worktrees are removed when their item lands, closes or is preserved to a ref.
- **Limit.** Disk. The drain reports the worktree count and refuses a new one only when the disk
  check fails, naming it.
- **Evidence.** "Free worker slots while a ready item waits" reads zero.

#### Retiring the `ItemWorktrees` toggle

*(`D-UD12`, the designer's decision; the owner may overturn it. Not yet built.)*

All five production CLI entry points (`planFace`, `onceFace`, and `loopFace` in
[`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go), `whyFace` in
[`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go), and `recoveryFace` in
[`tools/tillr-drain/recovery.go`](../../tools/tillr-drain/recovery.go)) run with
`ItemWorktrees = true`, leaving the `ItemWorktrees = false` branches dead in production. Across
non-test Go code on `0f602d00cf3e`, `ItemWorktrees` appears 63 times in 23 files under
`tools/tillr-drain/`: 5 sites in top-level `main.go`, `recovery.go`, and `why.go`; 38 sites across
17 files in `tools/tillr-drain/drain/` (`blocked.go`, `completion_handoff.go`, `ended_item_lane.go`,
`heavy_link.go`, `held_lane.go`, `lane_rotation.go`, `live_scale.go`, `loop.go`, `owner_answer.go`,
`owner_question.go`, `pass.go`, `recovery.go`, `settings_reload.go`, `split.go`,
`start_coordinator.go`, `why.go`, and `worktree_collect.go`); and 20 sites across 3 files in
`tools/tillr-drain/internal/planner/` (`plan.go`, `returned_lane.go`, and `types.go`, including
pool-lane helpers `freeLane` and `freeLaneOverLaterReservation`, plus the exported bridge
`FreeLane` in `tools/tillr-drain/internal/planner/bridge_exports.go`).

Because `LoopConfig.ItemWorktrees` (`tools/tillr-drain/drain/loop.go`) and `Pass.ItemWorktrees`
(`tools/tillr-drain/internal/planner/types.go`, JSON tag `item_worktrees`) default to `false`,
hundreds of existing tests still rely on pool-lane mode, where a run takes a shared lane such as
`lane-1` instead of its item's own directory. They include `refusalLoopFixture.loop` in
[`tools/tillr-drain/drain/stage_refusal_test.go`](../../tools/tillr-drain/drain/stage_refusal_test.go)
(used via `passFixture` across 301 `drain/` test files), 184 test files constructing `Pass{}` or
`LoopConfig{}` without `ItemWorktrees`, and 263 `drain/` test files asserting pool-lane IDs (`lane-1`
or `express-1`). Deleting the toggle before those tests migrate breaks `go-test-tillr-drain`.

Retirement therefore lands in three trunk-green phases. Phase 2 has two steps, so there are four
separately landed commits. Each one runs targeted Go tests and `just pack-sync`, and records any
deleted top-level test in
[`tools/tillr-drain/retired-tests.json`](../../tools/tillr-drain/retired-tests.json).

A single request for the whole retirement is filed as a
[split](./tillr-item-split.md#72-parts-and-the-parent) with one required part per commit, not as an
amendment with deferred follow-ups. The follow-ups an amendment files wait only on the amended item
(`recordDeferrals` in `tools/tillr-item/item/amendment_deferral.go`), so Phase 3 could start before
Phase 2 landed. A split part can name the parts it follows, and the parent request finishes only when
its own criteria hold on the trunk.

1. **Phase 1 - `internal/planner/` tests and dedicated pool-lane drain tests.** Keep
   `LoopConfig.ItemWorktrees` and `Pass.ItemWorktrees` intact and change no non-test Go file.
   - In `tools/tillr-drain/internal/planner/`, nine test files call the planner with a `Pass` that
     leaves the toggle off: `circuit_breaker_test.go`, `dispatch_scope_test.go`,
     `fast_path_test.go`, `pending_lane_release_test.go`, `plan_perf_test.go`, `planner_test.go`,
     `principle_zero_test.go`, `profile_test.go`, and `soft_disjoint_test.go`. Set
     `ItemWorktrees: true` on those passes, and restate the expected lane as the item's own
     directory where a test asserts one. In `unleased_kept_test.go`, delete the
     `not item worktrees` row.
   - `caps_test.go` and `stale_pool_cap_test.go` already set the toggle. `compact_payload_test.go`
     and `candidate_carried_test.go` build no `Pass`; their `lane-1` values are stored record data.
     None of the four needs a change.
   - In `tools/tillr-drain/drain/`, delete the toggle-off half of
     `TestItemWorktreesPlanOrdinaryLimitAndDeferral` (`item_worktrees_plan_test.go`); run every mode
     of `TestRetriedLastPieceStartsFromKeptPieces` (`piece_retry_kept_work_test.go`) with the toggle
     on; and retire `TestItemWorktreesLoopLetsExistingPoolLaneRunsFinish`
     (`item_worktrees_restart_ext_test.go`), or rewrite it so that no loop starts with the toggle
     off. `TestItemWorktreesPlanExpressAndDesk` and `TestItemWorktreesPlanKeepsExistingDirectory`
     already run with the toggle on and stay.
2. **Phase 2 - remaining `drain/` legacy tests.** Keep the toggle intact.
   - **Step 1, the fixture default.** `refusalLoopFixture.loop` sets `ItemWorktrees: true`, except
     for tests named in one test-only list of those that still need pool-lane mode. The list holds
     only tests that fail without the exception, so the trunk stays green and the list measures
     what is left. This step does not depend on Phase 1.
   - **Step 2, the migration.** Migrate or retire every listed test and every other
     `tools/tillr-drain` test that builds a `Pass` or `LoopConfig` with the toggle off, then delete
     the list. If this is larger than one candidate should be, it is split again along the list.
3. **Phase 3 - production toggle, false branches, and remaining cleanup.** This follows Phase 1 and
   both steps of Phase 2. Remove `LoopConfig.ItemWorktrees` and `Pass.ItemWorktrees`, and delete
   every remaining non-test site of the toggle. Take the list from
   `rg -n ItemWorktrees tools/tillr-drain --glob '*.go'` when the phase starts, because the count
   above is a snapshot; the separate `SkipKnownItemWorktrees` directory-cleanup option in
   `tools/tillr-drain/internal/dirgc/gc.go` also matches that search and stays. Delete the dead
   pool-lane helpers (`freeLane`, `freeLaneOverLaterReservation`, and the exported bridge `FreeLane` in
   `tools/tillr-drain/internal/planner/bridge_exports.go`), drop redundant `ItemWorktrees: true`
   assignments and any remaining unnamed test fixtures or stale entries in
   [`tools/gate-timing-declarations.json`](../../tools/gate-timing-declarations.json), and run
   `just pack-sync`.

### 6.5 Rule 5: one item's fault holds that item and nothing else

- **The loop ends for two reasons only:** the operator stopped it, or the store cannot be read.
  Every other error belongs to an item, a lane or a check and becomes a hold with a named cause.
- **No flag set by one item's failure is read by another item's start.**
- **Enforced by fault injection.** For every step in a pass that touches git, the store or a
  process (stage, pin, preserve, record, start a gate, land, clean up), a test makes that step fail
  and asserts three things: the loop keeps running, the item is held with the cause, and a second
  ready item starts. A new step added without its row fails the test that lists the steps.
- **Evidence.** The count of loop exits not asked for by the operator is zero.

### 6.6 Rule 6: a drain build runs the live queue only after it passes the scenarios

> **Owner ruling (2026-12-22, overturning `D-UD5`):** Synchronous scenario-suite admission inside `just tillr-roll` is retired. Every commit on `main` already passed the fast pre-land gate, and running the 5-minute `tools/tillr/scenario` suite synchronously inside `just tillr-roll` timed out under live drain CPU load, stranding the dogfooding drain 52 commits behind `HEAD` while other jails pull `HEAD` directly. `just tillr-roll` now verifies only fast build + targeted binary unit/smoke checks (completing in seconds) before atomically installing rolled binaries, with fast rollback (`--rollback`) intact; full scenario-suite verification runs asynchronously in the heavy trunk proof and CI. Incident-class scenario authoring (`D-UD6`) remains in force.

Every incident class still becomes a scenario (`D-UD6`).

1. A landing that changes the drain builds the new binary and runs fast targeted binary unit/smoke checks.
2. On green, the loop swaps to the new binary between two passes without holding worker starts; `--rollback` restores the prior binary if a rolled build misbehaves.
3. Full scenario-suite verification runs asynchronously in the heavy trunk proof and CI; a red scenario is a trunk failure that rule 2 repairs.

- **Trigger.** Each new drain build; not a timer.
- **Rule for the future.** An incident is closed only when its scenario exists (`D-UD6`).
- **Forbidden.** A scenario does not sleep, read the clock or depend on machine load.
- **Evidence.** The loop's build line names the rolled commit SHA (fast smoke-admitted; full scenario verification tracked by the async heavy proof).

### 6.7 Rule 7: a hold names the operator only for a decision the rulebook reserves

| Hold | Who moves it under this rule |
| :--- | :--- |
| Worker needs a path outside its fence | Nobody: there is no fence ([OQ-UD4](#OQ-UD4)). One deny-list protects shared state from every worker, and the judge checks that the change does what the words ask and nothing more ([the vocabulary design](./tillr-vocabulary.md#51-the-work-and-its-statement)) |
| Repeated verifier refusals | The item's designer step reads them and rewrites the item or splits it |
| A verdict about the worker's report, not the candidate | The verifier corrects its verdict against the same candidate; the worker has nothing to amend |
| Blocker has landed | The drain |
| Blocker's landing was rewritten to a patch-identical trunk commit | The drain ([Rewritten blocker landings](#rewritten-blocker-landings)) |
| Blocker was closed and filed again | The new item records what it replaces, and waiters follow |
| Worker stopped for a red trunk | The drain, when the named check is green |
| A landed design with decisions ready to build | [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md) |
| An open question no roadmap links | The repository's finishing check fails while `vantage-check index` lists any |

- **Enforced by the table of hold reasons.** Each reason declares its mover. A reason whose mover
  is the operator must also declare which decision it reserves; the test that reads the table fails
  otherwise. This extends
  [principle 13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act).
- **Evidence.** The count of items held on the operator for longer than one check-in.

#### Rewritten blocker landings

*(`D-UD11`, the designer's decision; the owner may overturn it. Built.)*

An item that waits on a landed blocker reads the blocker's recorded trunk commit. When trunk history
is rewritten, that commit is no longer an ancestor of `refs/heads/main`, and the waiter is held as
`blocker-landing-not-on-trunk`.

**When the patch matches, no judgment is owed.** At pass start the drain checks each trunk landing
whose recorded commit is not on `refs/heads/main`. If that commit's `git patch-id --stable` matches
exactly one commit between their merge base and `main`, the drain records the pair in
`trunk_rewrites`, moves the landing's marker ref, and appends a `drain.trunk-rewrite-absorbed`
event. Proof admission is unchanged: the waiter is ready if the replacement is in
`refs/tillr/green`, and otherwise waits for the trunk proof. Fork delivery branches and commits
sharing no history with `main` are skipped.

**When no unique match exists, the owner moves.** An empty commit, a rewrite that changed the diff,
a duplicated patch, or a dropped commit changes what counts as landed. The hold names the owner and
the command: `tillr drain accept-rewrite` maps an unmapped landing onto an ancestor of `main`. The
hold rule's mover is the quoted line "the owner; restore the named landing to the trunk, or map its
replacement with tillr drain accept-rewrite" in
[`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go).

### 6.8 Rule 8: noticing does not depend on anyone being awake

This rule needs [`tillr-watch.md`](./tillr-watch.md): alerts go to the foreground agent, and the
utility executes no remedy of its own. This design adds the first rule set and one requirement on
delivery.

| Rule | Fires when | Default |
| :--- | :--- | :--- |
| Trunk red, no resolution | The proof is red and neither a green proof nor a verified legacy drop has followed; a trunk repair that is neither blocked nor finished holds the alert back | 10 minutes |
| Repair refused | A fixer for the same check is refused a second time | 2 refusals |
| Slot idle with work ready | A worker slot is free while a ready item waits | 2 minutes |
| Held on a person | An item's mover is the operator or the owner | immediately (designer's refinement of `D-UD10`, which the owner may overturn; existing `drain-operator-hold.toml` and `drain-obstacle-hold.toml` already alert immediately) |
| Loop exit | The loop ends without an operator stop | immediately |
| Backend closed | A seat's backend refuses for quota or credentials | immediately |
| Same class twice | A second incident is filed under a class that already has one this run | 2 incidents |

**Rule 8 producer and rule readiness** *(designer's implementation split into watch-only and
producer-backed rules, which the owner may overturn; all seven rows and all three producers are now
built on `main`)*:

- **Trunk red, no resolution:**
  [`tools/tillr-watch/rules/trunk-red-no-repair.toml`](../../tools/tillr-watch/rules/trunk-red-no-repair.toml)
  (introduced in `0994e270`, changed to the current resolution semantics in `5542435b`), observing
  red `drain.heavy-progress` until a green proof or a successful historical revert/drop clears it.
  An active drain-filed repair (a `fixer-main-*` item, or any item with `trunk_repair` set) holds
  the alert back, across later red proofs too. Blocking the repair, or closing it without landing
  it, lets the alert fire. A landed repair ends the wait until the next proof.
- **Held on a person:**
  [`tools/tillr-watch/rules/drain-operator-hold.toml`](../../tools/tillr-watch/rules/drain-operator-hold.toml)
  and
  [`tools/tillr-watch/rules/drain-obstacle-hold.toml`](../../tools/tillr-watch/rules/drain-obstacle-hold.toml).
- **Loop exit:**
  [`tools/tillr-watch/rules/drain-loop-fault.toml`](../../tools/tillr-watch/rules/drain-loop-fault.toml)
  (immediate `predicate_match`) and
  [`tools/tillr-watch/rules/drain-loop-no-pass.toml`](../../tools/tillr-watch/rules/drain-loop-no-pass.toml)
  (`duration_without_event`, `threshold_duration = "5m"`, `window = "24h"`).
- **Backend closed:**
  [`tools/tillr-watch/rules/drain-backend-closed.toml`](../../tools/tillr-watch/rules/drain-backend-closed.toml).
- **Repair refused (per check):** `attachRepairedChecks` in
  [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) records
  `repaired_checks` on fixer refusals. The legacy `appendRevert` path in
  [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)
  preserves that field when recording compatibility events; `verdictsLeftByReverts` in
  [`tools/tillr-drain/drain/revert_withdraw.go`](../../tools/tillr-drain/drain/revert_withdraw.go)
  and `droppedRevertFor` in `heavy_revert.go` are the readers that decode historical
  revert payloads (`c4106486`), without altering
  `drain-repeated-refusal.toml`'s cross-item cause grouping, observed by
  [`tools/tillr-watch/rules/drain-repair-refused.toml`](../../tools/tillr-watch/rules/drain-repair-refused.toml)
  (`df42aea9`, refined in `d93b819c`).
- **Slot idle with work ready:** `observeSlotIdle` in
  [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) and `RecordSlotIdle`
  in [`tools/tillr-drain/internal/storelog/slot_idle.go`](../../tools/tillr-drain/internal/storelog/slot_idle.go)
  emit `drain.slot-idle` and `drain.slot-idle-cleared` using worker-slot accounting (`c4106486`),
  observed by
  [`tools/tillr-watch/rules/drain-slot-idle.toml`](../../tools/tillr-watch/rules/drain-slot-idle.toml)
  (`df42aea9`, refined in `74afd0f5`). The rule is silent when the drain is waiting on purpose: every
  reason is a dispatch-scope pause or a backend quota window. A third such wait is decided and not
  built yet: the disk budget is full and an active worker holds it
  ([`D-WBE9`](./worktree-budget-largest-eviction.md#D-WBE9), a designer's decision the owner may
  overturn). A full disk with no active worker still alarms.
- **Same class twice:** `itemPayload.IncidentClass` (`json:"incident_class,omitempty"`) in
  [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go) records `incident_class`
  on `item.add` when supplied (`c4106486`), observed by
  [`tools/tillr-watch/rules/drain-same-class-twice.toml`](../../tools/tillr-watch/rules/drain-same-class-twice.toml)
  (`df42aea9`, verified in
  [`tools/tillr-watch/rule8_producer_rules_test.go`](../../tools/tillr-watch/rule8_producer_rules_test.go)
  and [`tools/tillr-item/incident_class_test.go`](../../tools/tillr-item/incident_class_test.go)).

**Delivery.** When a shared subscription reaches its limit the operator and the designers stop, and
for now that stop is accepted ([OQ-UD3](#OQ-UD3)): no route to the owner outside the session is
built. Rules 2 and 7 make the stop affordable, because a red trunk and a mechanical hold do not wait
for the operator. The ruling is revisited after the unattended night of
[Section 8](#8-what-done-looks-like).

**The operator's part, which is procedure and not mechanism:**

- A second incident of one class is reported to the owner as a statement about the class.
- An item's words separate what was observed from what the operator concludes.
- A record entry's time is read from the clock by the command that writes the entry.
- A report says only what has been done.

## 7. Every incident class and what stops it

| Class | Rule | Tier | Scenario or check that fails if it returns |
| :--- | :--- | :--- | :--- |
| A drain change lands red | 1 | structure | The lane gate plan includes every within-budget (`cpu_budget_ms <= pre_gate_budget_ms`) `lane_gate_selects` module suite for changed `tools/tillr*` / `tools/gate/` modules and defers over-budget whole-module suites to post-merge (`TestModuleSuiteSelectionInLaneGatePlan`, `TestGatePlanChecksFaceIncludesModuleSuiteAndKeepsShortGate`) |
| A repair refused for checks it cannot affect | 2, 3 | structure | A fixer lands its repair while a fork check is red |
| A red verdict discarded by a later landing | 2 | structure | A landing arrives after a red verdict; the repair is still filed |
| A later landing discards the repair obligation | 2 | structure | A red proof is followed by another landing; the same failure scope still has one linked or filed fixer |
| A held item keeps a lane | 4 | structure | Four items wait on a closed backend; a fifth, needing another backend, starts |
| One failure stops every start | 5 | structure | One staging failure; a second ready item starts in the same pass |
| A roll holds starts | 6 | structure | A roll is pending; a ready item starts |
| An item's error ends the loop | 5 | structure | Fault injection at pin and at preserve; the loop keeps running |
| A landed blocker's waiter stays held | 7 | structure | A blocker lands; its waiter is ready in the next pass |
| A rebase refused by upstream's own tests | 3 | structure | A rebase's gate runs only the packages the patches touch, with no credentials |
| A worker stopped at a path list | 7 | structure | A worker changes a path its item never listed and is not stopped; a path on the deny-list is refused with the entry named |
| Repeated refusals wait for the operator | 7 | structure | Repeated refusals go to the designer step |
| A landed design's build is not filed | 7 | structure | A landed design's ready decisions are queued |
| The subscription runs out | 2, 7 | accepted for now | None for the stop itself ([OQ-UD3](#OQ-UD3)); the scenarios of rules 2 and 7 run with no operator present |
| An alarm wakes nobody | 8 | signal | A closed backend raises an alert to the foreground agent |
| Operator conduct | 8 | procedure | None; the "same class twice" alert is its backstop |

## 8. What done looks like

One night, checked the next morning from the store and the log:

- Eight hours with no operator action and no owner action.
- The trunk has one deduplicated repair item for every unresolved red and is green at the end.
- No free worker slot while a ready item waited for longer than 2 minutes.
- No item held on the operator.
- No loop exit.

Until that night has happened, the claim "the drain repairs itself" is not made in any report.

## 9. What this does not change

- The short gate for every change outside the drain's own code.
- The landing transaction and its principles.
- The ruling against attempt counts, time limits that fail work, and fallbacks to another model.
- Who designs: only an item's designer changes its definition.
- The alerting utility's design, which stays in [`tillr-watch.md`](./tillr-watch.md).

## 10. Alternatives

| Alternative | Verdict |
| :--- | :--- |
| Change the drain by hand until it is stable | Rejected. It removes the only repeated test the landing path gets |
| Run the whole check program before every landing | Rejected. It gives up the short gate for every change to cure a problem that drain changes cause |
| Keep landing first and revert every regression | Rejected. The current rule is fix-forward after post-merge proof; an automatic revert erases landed work and is forbidden by [landing principle 17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking). |
| A second, always-on operator session | Rejected. It doubles the party doing by hand what rule 7 says the drain should do |
| Fix each incident as filed and add no rule | Rejected. It removes one cause at a time and leaves the class |

## 11. Risks

| Risk | Mitigation |
| :--- | :--- |
| Rule 1 slows drain changes so much that repairs queue up | Suites run outside the landing lock; a repair for a red trunk is a fixer and keeps the fixer's gate |
| The scenario suite becomes slow or flaky and blocks every roll | Scenarios may not sleep or read the clock; a red scenario is a trunk failure that files or links a deduplicated fix-forward repair like any other |
| Unlimited worktrees fill the disk | A reported count, a disk check before each new worktree, removal on land, close or preserve |
| With no fence a worker wanders outside its item | The deny-list refuses a committed change to shared state before the gate ([`D-VO14`](./tillr-vocabulary.md#D-VO14)), and the judge names any changed path the item's words do not account for |
| Alert rules fire constantly during the build-out | Thresholds are data the operator tunes, as [`tillr-watch.md`](./tillr-watch.md) designs |

## 12. Order of work

1. **Rule 2, the fix-forward repair that cannot be forgotten**, and **rule 5, fault injection**: a trunk that stays
   red and a loop that stops are the two ways a night is lost.
2. **Rule 7's fence retirement.**
3. **Rule 1**, drain changes prove their own suites before landing.
4. **Rule 6, the scenario suite.**
5. **Rule 3, outside inputs.**
6. **The rest of rule 7.**
7. **Rule 8**, once the delivery designed in [`tillr-watch.md`](./tillr-watch.md) is built.
8. **Rule 4**, last because it changes the most and because rules 5 and 7 remove most of what makes
   lanes scarce.
9. **The unattended night** of [Section 8](#8-what-done-looks-like).

## 13. Open Questions

None. Each ruled question is a row in [the ledger](#14-decision-ledger).

## 14. Decision Ledger

The `OQ-UD` rows are the owner's rulings. The `D-UD` rows are the designer's decisions, each the
owner's to overturn. A dash in **Built** means not verified as built.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-UD1"></a>[OQ-UD1](#OQ-UD1) | Owner ruling (2026-11-21): a change to the drain's own code waits for the drain's own suite before it lands. Reconciled with the owner's later 2026-12-03 `pre_gate_budget_ms` dividing-line ruling ([Operating rulings Section 3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)) and 2026-12-09 tight pre-merge gating ruling ([Section 3.7](../reference/operating-rulings.md#37-direct-execution-parity-zero-unnecessary-ceremony)) so within-budget `lane_gate_selects` module suites run pre-merge while over-budget suites (`go-test-tillr`, `go-test-tillr-drain`, `go-test-tillr-gate`, `go-test-tillr-item`) defer to post-merge `--heavy-tree` under budget pressure (designer's reconciliation; the owner may overturn it) | 2026-11-21 (refined 2026-12-03) | [Rule 1](#61-rule-1-the-drains-code-proves-its-own-suites-before-it-lands) | Yes: `lane_gate_selects` (`e328daa5`) and `checkExceedsPreGateBudget` (`4f32278e`, `65ea2a24`, `a7e35c3e`) in `tools/tillr-gate` and `tools/gate/checks/` |
| <a id="OQ-UD2"></a>[OQ-UD2](#OQ-UD2) | Owner ruling: the number the owner sets limits running workers; worktrees are not counted | 2026-11-21 | [Rule 4](#64-rule-4-workers-are-limited-worktrees-are-not) | Yes: `--max-agents` (with `--lanes` alias), deprecated/ignored `--worktree-count`, `ItemWorktrees: true`, and disk-only worktree budget (`66f173c0`, `a75a50b6`, `7e5a0c4a`) in `tools/tillr-drain` |
| <a id="OQ-UD3"></a>[OQ-UD3](#OQ-UD3) | Owner ruling: for now, accept that the operator and designers stop when the subscription runs out | 2026-11-21 | [Rule 8](#68-rule-8-noticing-does-not-depend-on-anyone-being-awake) | Accepted for now: no out-of-session delivery built |
| <a id="OQ-UD4"></a>[OQ-UD4](#OQ-UD4) | Withdrawn: the owner retired the fence on 2026-11-19, so nothing was left to rule. What is owed is that ruling's build | 2026-11-21 | [Rule 7](#67-rule-7-a-hold-names-the-operator-only-for-a-decision-the-rulebook-reserves) | Yes: active item path fences retired in favor of the shared-state deny-list (`5b84629d`, `dbccfb24`) in `tools/tillr-drain` |
| D-UD1 | A finished red proof gets one deduplicated fix-forward repair regardless of later trunk movement; automatic post-gate revert is removed by the 2026-12-22 amendment to landing principle 17. Designer's decision, amended by that standing principle | 2026-11-21 (amended 2026-12-22) | [Rule 2](#62-rule-2-a-red-trunk-is-repaired-by-a-fix-forward-item-that-cannot-be-forgotten) | Yes: red-proof repair filing, scoped deduplication, and open-item linking in `tools/tillr-drain`; automatic revert code remains only for historical event compatibility |
| <a id="D-UD2"></a>[D-UD2](#D-UD2) | A check with an input outside the tree reports and files work; it does not refuse a candidate | 2026-11-21 | [Rule 3](#63-rule-3-only-the-candidates-tree-can-refuse-a-candidate) | Partial: `outside_inputs` and `tier: live` schema and non-refusing runtime reporting built (`95833c6a`, `f17092df`) in `tools/tillr-gate`; `rg -n '"outside_inputs"\|"tier":\s*"live"' tools/gate/checks/ --glob '*.json'` currently finds 0 declarations on `main` |
| <a id="D-UD3"></a>[D-UD3](#D-UD3) | The fork gate tests the packages that differ between the upstream base and the fork head | 2026-11-21 | [Rule 3](#63-rule-3-only-the-candidates-tree-can-refuse-a-candidate) | Yes: `--upstream-base` fork-package scoping and `isLiveCredentialEnv` credential stripping built in `tools/tillr-gate` (`f17092df`, `TestForkGateAndRebasePackageSelection`, `TestForkGateRunsWithoutLiveCredentials`); the repository's fork-delivery subsystem was later removed in `bd2ffa38` |
| D-UD4 | The loop ends only on an operator stop or an unreadable store; fault injection at every effectful step enforces it | 2026-11-21 | [Rule 5](#65-rule-5-one-items-fault-holds-that-item-and-nothing-else) | Yes: `effectfulPassSteps` and `TestEffectfulStepFaultInjection` (`a7e6391d`, `ac8649a5`) in `tools/tillr-drain/drain/` |
| D-UD5 | **Overturned 2026-12-22 by owner ruling:** synchronous scenario-suite admission inside `just tillr-roll` is retired; a drain build rolls on fast build + targeted binary unit/smoke checks (holding no start, `--rollback` intact), while full scenario-suite verification runs asynchronously in the heavy trunk proof and CI | 2026-11-21, overturned 2026-12-22 | [Rule 6](#66-rule-6-a-drain-build-runs-the-live-queue-only-after-it-passes-the-scenarios) | Removal queued (`item-request-00818ece59`) |
| D-UD6 | An incident is closed only when its scenario exists | 2026-11-21 | [Rule 6](#66-rule-6-a-drain-build-runs-the-live-queue-only-after-it-passes-the-scenarios) | Yes: deterministic incident-class scenario suite (`3bff258f`) in `tools/tillr/scenario/incident_scenarios_test.go` |
| D-UD7 | A hold reason whose mover is the operator declares the decision it reserves, and a test reads the table | 2026-11-21 | [Rule 7](#67-rule-7-a-hold-names-the-operator-only-for-a-decision-the-rulebook-reserves) | Yes: `ReservedDecisionProblems` and `TestOperatorMovedRulesDeclareReservedDecision` (`5b84629d`) in `tools/tillr-drain/holdrules/` |
| D-UD9 | A refusal about the report amends the report and does not rebuild the candidate | 2026-11-21 | [Rule 7](#67-rule-7-a-hold-names-the-operator-only-for-a-decision-the-rulebook-reserves) | Yes: report-only refusal handling and `TestReportOnlyFindingCannotRefuseCandidate` (`d48f7785`) in `tools/tillr-drain/drain/` |
| <a id="D-UD10"></a>[D-UD10](#D-UD10) | The first alert rules and their defaults; refined on 2026-12-04 so "Held on a person" keeps the immediate default of existing `drain-operator-hold.toml` / `drain-obstacle-hold.toml`, with watch-only and producer-backed rules split for implementation. Designer's decision; the owner may overturn it | 2026-12-04 | [Rule 8](#68-rule-8-noticing-does-not-depend-on-anyone-being-awake) | Yes: all seven Section 6.8 rows (covered by `trunk-red-no-repair`, `drain-repair-refused`, `drain-slot-idle`, `drain-operator-hold`, `drain-obstacle-hold`, `drain-loop-fault`, `drain-loop-no-pass`, `drain-backend-closed`, `drain-same-class-twice`) and all three producers (`0994e270`, `5542435b`, `c4106486`, `df42aea9`) in `tools/tillr-watch`, `tools/tillr-drain`, and `tools/tillr-item` |
| D-UD11 | Map a rewritten trunk landing to its unique patch-identical commit on `main` at pass start; with no unique match, hold `blocker-landing-not-on-trunk` on the owner and let `tillr drain accept-rewrite` map it. Designer's decision; the owner may overturn it | 2026-11-21 | [Rewritten blocker landings](#rewritten-blocker-landings) | Yes: `drain.trunk-rewrite-absorbed` and the hold rule in `tools/tillr-drain` |
| <a id="D-UD12"></a>[D-UD12](#D-UD12) | Retire `LoopConfig.ItemWorktrees`, `Pass.ItemWorktrees`, and all `ItemWorktrees = false` branches in three trunk-green phases: (1) `internal/planner/` tests and dedicated pool-lane drain test paths; (2) remaining `drain/` legacy tests, first switching the `refusalLoopFixture.loop` default with a list of exceptions and then emptying that list; and (3) deleting the toggle, its non-test sites (plus `FreeLane`), and remaining fixtures. `just pack-sync` stays green, and no phase adds a failure to `go-test-tillr-drain`. Revised 2026-12-24: one broad request is filed as a split with a required part per commit, not as an amendment with deferred follow-ups, because amendment follow-ups cannot wait on each other; the Phase 1 file list was also corrected against the tree. Designer's decision; the owner may overturn it | 2026-12-17 (revised 2026-12-24) | [Retiring the `ItemWorktrees` toggle](#retiring-the-itemworktrees-toggle) | - |
