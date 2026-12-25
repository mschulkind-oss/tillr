---
title: "Shortening verify rounds: cheap checks first, rebase carry-over, and automatic escalation"
status: accepted
stage: DECIDED
stage-since: 2026-12-01
tags:
  - tillr
  - drain
  - gate
  - verify
  - split
  - design
summary: >
  Shortens verifier rounds on three fronts: run the declared offer-check set
  before the verifier (in-session at land and as a pre-verify drain backstop),
  carry passing verifier judgments across clean loop rebases with worktree-free
  three-way merge-tree verification rather than re-running commands or verifying
  from scratch, and escalate automatically inside tillr on a twice-refused
  unfixed criterion, an oversized first candidate (>27 files or >1,200 added
  lines), or crossed distinct-failing-causes thresholds without paging the owner
  or holding on the operator.
next: >
  Build the two remaining follow-on items in Section 7: the drain pre-verify
  backstop half of B2, and B7 (tracked as Task s6 in
  tillr-mechanic-escalation-plan.md). The in-session offer-check path, clean-rebase
  carry-over, repeated-unfixed escalation, and candidate-size split path are
  already built and remain settled; this design stays DECIDED until B2 and B7
  land.
depends-on:
  - landing-principles.md
  - ../reference/tillr-offer-checks.md
  - ../reference/tillr-verifier-judgment-across-rebase.md
  - tillr-item-split.md
  - tillr-mechanic-escalation.md
  - ../reference/tillr-judge-and-lifecycle.md
vantage:
  status-chip: true
---

# Shortening verify rounds: cheap checks first, rebase carry-over, and automatic escalation

**Status:** Updated 2026-12-13 and audited 2026-12-22 against the base commit
`3537bed9b836829a43a22f16795490721fc858ee` (originally authored 2026-12-01).
Settled under designer's decisions [`D-VRS1`](#D-VRS1), [`D-VRS2`](#D-VRS2),
and [`D-VRS3`](#D-VRS3) from the 2026-12-01 request (which the owner may
overturn). B1 (`5151a154`) and the in-session offer-check half of B2
(`b9207e3f`) are built and graduated to
[`tillr-offer-checks.md`](../reference/tillr-offer-checks.md); B3 (`d90a0b77`)
and B4 (`d24bb8f0`) are built and graduated to
[`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md);
and B5 (`cb7ddf2e`) and B6 (`360f76a7`) are built in `tools/tillr-drain`.
The 2026-12-22 audit found no superseding decision: the drain pre-verify
backstop half of B2 and post-settlement mechanic routing in B7 remain unbuilt,
so the design correctly remains `stage: DECIDED` rather than being promoted as
complete. On 2026-12-22, `rg -n 'checks --offer'
tools/tillr-drain/drain/workflow.go` returned no match, and
`rg -n 'ReasonEscalatedMechanic|drain\.escalated' tools/tillr-drain` returned no
router implementation. The check inventory did change (57 declarations, 19
selected offer checks with `10,200 ms` of declared item budgets), and the
statements below are audited to that live inventory.

> **In short.** Stop paying 30-minute verifier rounds for defects a 200 ms static
> check catches, for clean rebases whose authored change never moved, and for
> unfixed or oversized candidates that belong on the `design` seat.

**Why it matters.** Measured on 2026-12-01 across the twelve items with the most
attempts (~4,100 run-minutes), the drain lost 333 minutes verifying rebased
candidates from scratch (one candidate verified three times in a row), hit 9
gate failures only after verify (three from the 200 ms `elapsed-time` check),
looped three items on the same criterion marked not-fixed across consecutive
rounds, sent 33- and 58-file first candidates past the 27-file limit, and held
an item for 8.6 hours after crossing `distinct_failing_causes` only to resume it
unchanged.

**The shape.** Three decisions tighten the loop around the `verify` seat:
cheap `tier: "fast"` checks run before `verify` ([`D-VRS1`](#D-VRS1)), a passing
verifier judgment survives clean loop rebases with gate-only re-checking
([`D-VRS2`](#D-VRS2)), and three concrete signals escalate automatically to
`design` or `mechanic` with zero owner pages ([`D-VRS3`](#D-VRS3)).

**Cost.** The selected offer declarations carry a combined `10,200 ms`
`budget_ms` (`7,200 ms` from 18 fast checks plus the `3,000 ms`
`drain-architecture` opt-in) before entering `verify`. These budgets are
admission targets, not kill timers, so actual runtime can exceed `10,200 ms`.
Cached loop-owned `scope: "tree"` evidence can make a later landing-gate hit
cost `0 ms`, but a worker-lane offer pass is deliberately not published as
evidence. Oversized first candidates pause for a `design` split-or-keep
decision before their first verify run.

**Start at [Section 2](#2-point-1-cheap-gate-checks-run-before-the-verifier-d-vrs1)**
- the three decisions and their exact boundaries sit in Sections 2 through 4,
checked against [`landing-principles.md`](./landing-principles.md) in
[Section 5](#5-check-against-landing-principles).

**Needs your ruling:** None - designer's decisions [`D-VRS1`](#D-VRS1),
[`D-VRS2`](#D-VRS2), [`D-VRS3`](#D-VRS3), and [`D-VRS4`](#D-VRS4) sit in the
[Decision Ledger](#decision-ledger), which the owner may overturn. The optional
per-check `"offer"` manifest override is settled as Option C under
[`OQ-OCH1`](../reference/tillr-offer-checks.md#OQ-OCH1) in
[`tillr-offer-checks.md`](../reference/tillr-offer-checks.md).

**Reads with:** [`landing-principles.md`](./landing-principles.md) (the
standing rules every decision here is checked against),
[`tillr-offer-checks.md`](../reference/tillr-offer-checks.md) (in-session `land` offer
checks and [`OQ-OCH1`](../reference/tillr-offer-checks.md#OQ-OCH1), built and graduated to `CURRENT`),
[`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md)
(clean-rebase judgment carry-over, built in `d90a0b77` and `d24bb8f0` and graduated to `CURRENT`),
[`tillr-item-split.md`](./tillr-item-split.md) (candidate-size signal `S1` and
split filing), and
[`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md) (fixed
`[mechanic]` thresholds and post-settlement escalation routing).

---

## 1. Measurement and scope

Measured on 2026-12-01 across the twelve items with the most attempts (about
4,100 run-minutes):

- **Gate failures found only after verify:** 9, three of them the `elapsed-time`
  check on a new test.
- **Verifying from scratch after a rebase:** 333 minutes; one candidate was
  verified three times in a row.
- **Repeated unfixed refusals, oversized first candidates, and silent holds:**
  three items had the same criterion refused in consecutive rounds with the
  earlier finding recorded as `"not-fixed"`; two items' first candidates were
  33 and 58 files against a limit of 27; one item reached its
  `distinct_failing_causes` threshold at attempt 2, was held 8.6 hours, and
  then resumed unchanged.

**Scope note.** The same 2026-12-01 measurement also noted two other verify
costs: 1,245 minutes over 42 `not-done` refusals where rounds raised findings
one at a time (addressed separately by commit `cb5cb781`, which prompts the
verifier for all findings and the builder to run the named command), and 1,245
minutes of verify runs killed and restarted including one nine-hour hang
(a separate stall-watchdog concern outside this design). This document settles
only the three points requested: gate ordering against verify, post-rebase
verification, and automatic escalation signals.

---

## 2. Point 1: Cheap gate checks run before the verifier (`D-VRS1`)

*Designer's decision ([`D-VRS1`](#D-VRS1), from the 2026-12-01 request; the
owner may overturn this).* **Yes - the cheap gate checks run before the
verifier**, never after a 20–30 minute LLM verify round has already been spent.

### 2.1 Which checks count as cheap

Audited with `python3` over the 57 JSON manifests under
[`tools/gate/checks/`](../../tools/gate/checks/) on 2026-12-22: 18 declarations
are `tier: "fast"`, 39 are `tier: "heavy"`, and the effective offer policy selects
19 declarations.

- **Default cheap set (18 fast declarations):** Every fast manifest carries an
  explicit `budget_ms`; the budgets sum to `7,200 ms`, below
  `FastTierCapMS = 9000` in
  [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go). Running with
  `--scope-to-change` selects only those whose declared `reads` overlap
  `base..head`:

  | Scope | Count | Check IDs (`budget_ms`) |
  | :--- | :--- | :--- |
  | `change` | 8 | `citations` (400), `commit-identity` (200), `documents` (2,000), `elapsed-time` (200), `file-size` (200), `gate-budget` (300), `provenance` (300), `test-env-lint` (200) |
  | `tree` | 10 | `design-citations` (400), `disabled-tests` (200), `format` (400), `go-edges` (200), `no-python` (200), `pack-sync` (500), `scratch` (500), `sh-syntax` (300), `statemap` (500), `tracked-tillr` (200) |

- **Heavy checks excluded before verify (38 declarations):** The remaining heavy
  declarations, including `go-build`, `go-affected`, `go-vet`, `workflows`, and
  the test and integration suites, do not enter the offer set by default. They
  still run at the landing gate after verify passes.

- **Optional per-check override settled under [`OQ-OCH1`](../reference/tillr-offer-checks.md#OQ-OCH1):**
  A repository may opt a path-scoped seconds-long check into the set with
  `"offer": true` or opt a fast check out with `"offer": false`; an opted-in
  item requires `budget_ms <= 10000`. In this repository,
  [`drain-architecture.json`](../../tools/gate/checks/drain-architecture.json)
  opts in the heavy `TestArchitecture` check at `3,000 ms`, producing 19
  selected declarations and a `10,200 ms` aggregate declared budget. The
  selection rule is implemented and documented in
  [`tillr-offer-checks.md`](../reference/tillr-offer-checks.md). `go-build` is
  now a heavy declaration, so it is not an example of a default cheap check.

### 2.2 Where cheap checks execute and why two seams work as one

`tillr-gate checks` already executes completely outside `land.lock` and without
touching `.tillr/state.db`. Adding `--offer` (selecting only the cheap set
above, mutually exclusive with `--fast-tree`, `--heavy-tree`, and `--live`) lets
cheap checks run at two coordinated seams before any verifier session starts:

1. **In-session offer check (primary seam, `call-suspends` harnesses; built in `b9207e3f`):** Inside
   the worker's `land` call, `tillr-run offer-check` runs
   `tillr-gate checks --offer --scope-to-change` on the clean worktree before
   writing `landing-offer.json` ([`tillr-offer-checks.md`, Section 3](../reference/tillr-offer-checks.md#3-execution-boundary-and-trigger-order)).
   A `fail` verdict returns immediately as an error `tool_result` in the live
   builder session, writing `run.offer-check` to `offer-checks.jsonl` with zero
   `gate.started`, `gate.verdict`, or `drain.refusal` events.
2. **Pre-verify drain backstop (workflow transition seam; unbuilt):** In
   `Loop.settleNodeFormat`
   ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)),
   before advancing from the last `write` node (`build`) to the evaluator node
   (`verify`), `tillr-drain` runs the same `tillr-run offer-check` command
   outside `land.lock` ([`D-VRS4`](#D-VRS4)). Both seams therefore share one
   reader of the gate's answer, including a `tillr-gate` that exits without
   printing a verdict.
   - The worker lane deliberately does not publish new evidence
     ([`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1)),
     so a check that passed only inside `land` runs again here. The drain
     removes `TILLR_RUN_ID` from the command's environment. This makes it a
     loop-owned run, which may reuse and publish passing `scope: "tree"`
     evidence under `<git-common-dir>/tillr-gate/evidence/` for the landing
     gate.
   - For a `footer` or one-shot backend (where no in-session `land` hook ran),
     or a candidate whose commit changed outside `land`, any selected-check
     failure (for example `elapsed-time`, `format`, `pack-sync`, `documents`,
     `citations`, `provenance`, or the opted-in `drain-architecture` check)
     returns to `build` with concrete check output before `verify` is dispatched.
   - The return is recorded as `RefusalVerifyNotDone` with no verifier
     feedback. No verifier ran, so it does not count toward the
     verifier-attempt split limit or Signal A
     ([Section 4](#4-point-3-signals-that-escalate-to-design-or-split-with-no-page-to-the-owner-d-vrs3)).

### 2.3 Failure paths and degenerate cases

- **Check classifies as `unknown` (stall, missing external binary, crashed
  runner):** Never convicts the candidate. Unless `base..head` modified
  `.tillr.toml` or `<checks_dir>/` and broke declaration loading, `unknown`
  falls through without blocking `land` or `verify`, leaving stall-rerun and
  machinery holds to the landing gate.
- **`tillr-gate` exits without a verdict:** A declaration-loading error prints
  `tillr-gate checks: could not judge:` to standard error, exits
  `record.ExitExternal` and emits no verdict envelope. Other machine faults use
  the same exit code, so the code alone proves nothing. The backstop refuses
  only when `base..head` edited `.tillr.toml` or `<checks_dir>/` and the error
  is a settings or check-declaration error; every other case proceeds to
  `verify`.
- **Fast `scope: "tree"` check already red on untouched `base_sha`:** The
  builder reports `OBSTACLE: trunk` (naming the check and `base_sha`), or the
  pre-verify backstop replays the failing checks on the base
  (`Loop.trunkAlreadyRed`) and sends the candidate on to `verify` without
  charging it. The landing gate still owns filing a fixer, holding or rebasing.
  A replay that cannot judge does not acquit, as at the landing gate.
- **Zero matching cheap checks (e.g. minimal fixture or disjoint `reads`):**
  Exits `0` with `0` executed checks and proceeds directly to `verify`.

---

## 3. Point 2: After a rebase, carry passing judgment over - neither command replay nor verify-from-scratch (`D-VRS2`)

*Designer's decision ([`D-VRS2`](#D-VRS2), from the 2026-12-01 request; the
owner may overturn this).* **After a clean loop-made rebase, the verifier does
neither "re-run earlier commands" nor "verify from scratch": a completed passing
verifier judgment carries over directly, and only the landing gate runs once on
the rebased `(new_base, prepared_tree)`.** Verify from scratch runs only when a
rebase changes authored semantics or invalidates the binding.

This decision aligns with and extends
[`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md)
([`D-VJR1`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR1),
[`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2), and
[Landing Principle §18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)),
built on `main` in `d90a0b77` and `d24bb8f0` and graduated to `CURRENT`.

### 3.1 Why not "re-run the earlier commands" and why not "verify from scratch"

| Option | Verdict | Reason |
| :--- | :--- | :--- |
| **Carry over passing judgment; gate runs once on rebased tree** | **Chosen ([`D-VRS2`](#D-VRS2))** | `Trunk.Squash` already three-way-merges `base..head` onto a moved trunk *after* the gate without a second verifier or command replay. Performing that conflict-free three-way merge *before* the gate and running the full landing gate (`go-affected` + fast checks) on `(new_base, prepared_tree)` is strictly stronger than post-gate squash and keeps verifier cost at one run per authored candidate. |
| **Re-run earlier verification commands** | **Rejected** | First, no structured command record exists today: `eval.output` stores only freeform prose (`Reason`) and informal tags (`Evidence`), while `proc-exec.jsonl` logs raw shell commands (`ls`, `git status`, `set -euo pipefail`) with no semantic binding to criteria. Second, building a structured command schema and headless replay engine duplicates the landing gate: `go-affected` and declared checks already compile and test the rebased tree, whereas replaying an ad-hoc subset of worker commands misses cross-file semantic breaks on the merged tree. |
| **Verify from scratch (current behavior)** | **Rejected** | Measured on 2026-12-01 (333 minutes lost; one candidate verified three times in a row) and 2026-11-30 (100 re-judgments averaging 30.5 minutes each). Scales verifier cost linearly with trunk-repair velocity and holds shared paths across repeated 30-minute runs. |

### 3.2 Rebase path matrix: carry over vs. verify from scratch

All four rebase paths in [`tools/tillr-drain/`](../../tools/tillr-drain/) have
explicit, non-overlapping rules:

| Rebase path | Code site | Verifier action | Binding check |
| :--- | :--- | :--- | :--- |
| **Clean pre-gate rebase onto repaired or overlapping trunk** | `Loop.preRebaseRepairedTrunk` in [`trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) | **Carry over** completed passing `JudgeReceipt`; run gate only | `joinmerge.RebasePreservesTree` against `(JudgedBase, Options.Head, BaseSHA, workerHead)` |
| **Mirror-only conflict rebase** | `Loop.repairMirrorOnlyConflict` in [`conflict.go`](../../tools/tillr-drain/drain/conflict.go) | **Carry over** completed passing `JudgeReceipt`; run gate only | `joinmerge.RebasePreservesTree` (allowing derived `PackMirrorModule` paths matching `targetBase^{tree}`) |
| **Stale-base retry rebase** | `Loop.rebaseCandidateOntoTip` in [`trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) | **Carry over** completed passing `JudgeReceipt`; run gate only | Same `joinmerge.RebasePreservesTree` check; keeps `RebasedFromHead = H_0` |
| **Non-mirror conflict resolution (`-cfix`)** | `Loop.conflictFix` in [`conflict.go`](../../tools/tillr-drain/drain/conflict.go) | **Verify from scratch** (worker authored a new resolution commit) | Bounded without a counter by `D-JL12` |
| **Unfinished / invalidated receipt** | `len(receipt.Raw) == 0`, or `item.CheckJudge` fails (`criterion-hash`, `evaluator-binding`, `amendment-stale`) | **Verify from scratch** | Fresh judge run on `workerHead` |
| **Worker mid-run rebase before verify** | `lane-rebase` / `rebase_trunk` ([`tillr-green-trunk-worker-rebase.md`](../reference/tillr-green-trunk-worker-rebase.md)) | **Verify once** when the candidate reaches `verify` (no prior receipt exists) | Standard `Options.Head == workerHead` |

If `receipt.JudgedBase != ""` and `joinmerge.RebasePreservesTree` returns
`false` (the candidate tree is not the conflict-free three-way merge of the
judged change onto `BaseSHA`), the drain refuses the receipt as
`ReasonJudgeUnreadable` (`evaluator-candidate`) rather than silently carrying it
over. Pre-upgrade in-flight receipts (`JudgedBase == ""`) use
`InferPreUpgradeJudgedBase` (`git merge-base <H_0> <B_k>`) and fall back once
to `-fresh` only if `H_0` was garbage-collected before upgrade.

---

## 4. Point 3: Signals that escalate to `design` or split, with no page to the owner (`D-VRS3`)

*Designer's decision ([`D-VRS3`](#D-VRS3), from the 2026-12-01 request; the
owner may overturn this).* Fixed thresholds and structural repeat signals route
work automatically to `design` (or `mechanic` -> `design`) inside tillr; **none
of them ever pages the owner, holds on `"the operator"`, or stops progress.**

### 4.1 Signal A - Criterion refused twice unfixed (`repeated-unfixed-criterion`)

*(Built on `main` in `cb7ddf2e`.)*

- **Why the pre-B5 check missed it or stalled on a human (at `f30d066303a4`):**
  Before `cb7ddf2e`, `collectVerifyFeedback` in
  [`tools/tillr-drain/drain/verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go)
  detected a repeat only when **both** the finding text and
  `verifyFindingSnapshot` (`git ls-tree` hash of cited paths) were identical
  (`prior.Snapshot == finding.Snapshot`). When a builder edited the file without
  fixing the defect, the snapshot hash moved and the repeat was invisible, so
  the item looped back to `build`. Conversely, when the snapshot *was*
  unchanged, `verifyRepeatHold` wrote `reasonVerifyTriage` (`"verify-triage"`),
  whose mover in
  [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)
  was `"needs you"` / `"the operator"`, while `EarlierFindingFates`
  (`Fate == "not-fixed"`) was advisory only.
- **Trigger (pure decision):** At `RefusalVerifyNotDone`, inspect the
  immediately preceding `verify-not-done` refusal in the current convergence
  epoch. Signal A fires when **either**:
  1. Any criterion `C` is `not-done` in both consecutive verify rounds **and**
     `output.EarlierFindingFates` records at least one entry for `C` with
     `Fate == "not-fixed"` (regardless of whether `verifyFindingSnapshot`
     changed); **or**
  2. An identical finding text repeats on an unchanged `verifyFindingSnapshot`
     (existing repeat condition).
- **Action (effectful shell):** Release the build lane, pin the candidate, and
  route the item automatically to the `design` seat
  (`ReasonVerifyRepeatedUnfixed`) with both consecutive verdicts, the
  `"not-fixed"` finding fates, and the diff attached. `design` either splits the
  item (`FileSplit`), amends a defective or ambiguous criterion, or writes a
  concrete plan/diagnosis for the next builder run. Retire the `"needs you"` /
  operator hold on `verify-triage`.

### 4.2 Signal B - First candidate over the size limit (`S1`: `> 27` files or `> 1,200` added lines)

*(Built on `main` in `360f76a7`.)*

- **Why 33- and 58-file first candidates slipped past before B6 (at `f30d066303a4`):**
  Before `360f76a7`, `MeasureCandidateSize` (`[candidate_size]` defaults
  `file_limit = 27`, `added_line_limit = 1200`, excluding derived pack-mirror
  paths) ran **only** on `RefusalVerifyNotDone`, never before verify and never
  on `RefusalGate`. Even on `RefusalVerifyNotDone`, `verifierSplitCall` in
  [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)
  returned `nil, nil` whenever `requestWordsFor` was `nil` (excluding every
  document-backed, design-backed, and generated item) or whenever
  `repeatedFinding != ""` (suppressing a split right when an oversized item was
  also failing repeatedly).
- **Trigger (pure decision):** Measure `MeasureCandidateSize` (`git diff --numstat`
  from `BaseSHA` to `workerHead`, excluding derived pack-mirror paths) at the
  **pre-verify transition** on a candidate that has not yet been judged (as well
  as at `RefusalVerifyNotDone` and `RefusalGate`). Signal B fires when
  `files > file_limit` (`27`) **or** `added_lines > added_line_limit` (`1200`),
  **and** `S1AnsweredNoSplit` has not already been recorded for the item in the
  current convergence epoch.
- **Action (effectful shell):** Pin the candidate as the donor, release the
  lane, record a split call (`ReasonSplitCallDesign`), and dispatch the `design`
  seat **before** spending a 30-minute verify run. `design` either splits the
  item into smaller parts (each under `S1`) or records `"no split"`
  (`S1AnsweredNoSplit`), after which the candidate proceeds immediately to
  `verify` and lands whole. This applies to **all** item kinds (removing the
  `requestWordsFor == nil` filter) and is **never** suppressed by
  `repeatedFinding != ""`. A candidate already accepted by its verifier is still
  never split on size alone (preserving the accepted-candidate half of
  [`D-SP4`](./tillr-item-split.md#decision-ledger)).

### 4.3 Signal C - Active escalation on `distinct_failing_causes` and `non_converging_refusals`

- **Why the attempt-2 item sat 8.6 hours and resumed unchanged:** On
  `f30d066303a4`, `tools/tillr-drain/internal/mechanic/readings.go` computes
  `DistinctFailingCauses.Held = true` (`>= 4`) and
  `NonConvergingRefusals.Held = true` (`>= 5`) as display-only telemetry.
  Because the unified post-settlement router (Task `s6` of
  [`tillr-mechanic-escalation-plan.md`](./tillr-mechanic-escalation-plan.md)) is
  unbuilt, crossing the threshold has no automatic mover, inviting manual holds
  followed by unchanged `tillr drain retry` resumes.
- **Trigger and action:** Wire the post-settlement router in
  [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and
  [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go):
  when `DistinctFailingCauses.Held` (`>= 4`) or `NonConvergingRefusals.Held`
  (`>= 5`) holds at refusal settlement, route automatically to `SeatMechanic`
  (`ReasonEscalatedMechanic`) - or directly to `design` when no `mechanic` seat
  is configured in the backend policy - and from `mechanic` to `design` after
  `mechanic_refusal_limit` (`3`). The planner's part of Task `s6` must use its own
  store snapshot and allocate no further non-mechanic attempt once the reading
  is held ([`D-RVE4`](./review-recorded-verification-evidence.md#D-RVE4)).
  Never park the item on `"the operator"` or the owner, and never resume the item
  unchanged. The 2026-12-22 removal of automatic post-gate trunk revert in
  [Landing Principle §17](./landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking)
  does not change this routing decision: mechanic/design escalation is about
  diagnosis and fix-forward progress, not reverting a landing.

### 4.4 Precedence when multiple signals fire on the same refusal

If more than one escalation signal holds on the same refusal, one deterministic
rule chooses the next seat so concurrent handlers never double-route:

1. **Signal B (`S1` oversized candidate, no prior `S1AnsweredNoSplit`)** takes
   precedence over Signal A and Signal C: splitting an oversized change first
   shrinks the problem before diagnosing individual criteria or test causes.
2. **Signal A (`repeated-unfixed-criterion`)** routes directly to `design`.
3. **Signal C (`DistinctFailingCauses.Held` or `NonConvergingRefusals.Held`)**
   routes to `mechanic` (falling back to `design` if `mechanic` is unconfigured).

No signal ever increments an attempt cap that stops work, and no signal pages
the owner; the owner is reached only if `design` itself emits an explicit
`NEXT-ACTOR: owner` objection on an owner-reserved choice.

---

## 5. Check against landing principles

Every decision in Sections 2 through 4 is checked against
[`docs/design/landing-principles.md`](./landing-principles.md):

| Decision | Principles checked | How the decision satisfies each principle |
| :--- | :--- | :--- |
| **Point 1: Cheap checks before verify ([`D-VRS1`](#D-VRS1))** | [§1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§5](./landing-principles.md#5-only-verdicts-charge), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) | Every pre-verify failure names the exact check, command, and failing output ([§1](./landing-principles.md#1-a-refusal-must-be-a-verdict)); loop-owned passing `scope: "tree"` evidence is kept under `<git-common-dir>/tillr-gate/evidence/`, so the landing gate can reuse it in `0 ms` and still gates what will be the tip once ([§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)); in-session failures emit `run.offer-check` with zero `gate.*` or `drain.refusal` events ([§5](./landing-principles.md#5-only-verdicts-charge)); `unknown` outcomes never convict the candidate and fall through to gate stall movers ([§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act)). |
| **Point 2: Rebase carry-over, gate only ([`D-VRS2`](#D-VRS2))** | [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§4](./landing-principles.md#4-every-outcome-is-state-changing), [§5](./landing-principles.md#5-only-verdicts-charge), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), [§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree) | Verifies three-way merge-tree equivalence (`git merge-tree --write-tree`) rather than patch identity ([§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch)); keeps verifier cost at one run per authored candidate independent of trunk velocity ([§3](./landing-principles.md#3-gate-what-will-be-the-tip-once)); eliminates repeated `-fresh` re-verify loops ([§4](./landing-principles.md#4-every-outcome-is-state-changing), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop)); never invalidates a valid pass for an unrelated trunk repair that landed while the candidate waited ([§5](./landing-principles.md#5-only-verdicts-charge), [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), [§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)). |
| **Point 3: Automatic escalation on repeat, size, and causes ([`D-VRS3`](#D-VRS3))** | [§4](./landing-principles.md#4-every-outcome-is-state-changing), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out), [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [§15](./landing-principles.md#15-land-the-smallest-functional-change), [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr) | Every escalated refusal changes state into a `design` or `mechanic` run rather than looping or resuming unchanged ([§4](./landing-principles.md#4-every-outcome-is-state-changing), [§6](./landing-principles.md#6-a-budget-escalates-it-does-not-loop), [§11](./landing-principles.md#11-a-failure-is-diagnosed-not-waited-out)); retires the `"needs you"` operator hold on `verify-triage` so every hold names an active in-tillr mover ([§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)); catches oversized first candidates (>27 files or >1,200 added lines) before verify so cohesive subsets land independently ([§15](./landing-principles.md#15-land-the-smallest-functional-change)). |

---

## 6. What done looks like

1. A candidate that violates a selected offer check receives that failure before
   verify (inside `land` on `call-suspends` harnesses, or at the pre-verify
   transition on `footer` harnesses) with zero verifier runs started and zero
   `gate_refusals` incremented for in-session offer rejections. The selected set
   is dynamic; the current 19 checks declare `10,200 ms` aggregate `budget_ms`,
   and `go-build` is heavy rather than selected by default.
2. A verified candidate rebased cleanly by `preRebaseRepairedTrunk`,
   `repairMirrorOnlyConflict`, or `rebaseCandidateOntoTip` logs
   `carrying verifier judgment` and enters the landing gate directly with zero
   `-fresh` verifier runs, while any tampered or non-three-way-equivalent head
   is refused as `ReasonJudgeUnreadable`.
3. An item whose verifier refuses the same criterion in two consecutive rounds
   with `"not-fixed"` in `EarlierFindingFates` - even after the builder edited
   cited files - routes automatically to `design` with zero `verify-triage`
   operator holds.
4. Any item (request, document-backed, or generated) whose first candidate
   exceeds 27 files or 1,200 added lines (excluding derived pack-mirror paths)
   pins the donor and routes to `design` for split-or-keep before entering
   `verify`, proceeding to `verify` only if `design` records `"no split"`.
5. An item that crosses `distinct_failing_causes >= 4` or
   `non_converging_refusals >= 5` routes immediately at refusal settlement to
   `mechanic` (or `design`) with zero idle holds and zero unchanged resumes.

---

## 7. Build items that follow

Each build item lands independently and respects `TestArchitecture` in
[`tools/tillr-drain/`](../../tools/tillr-drain/):

| Build item | Scope and touchpoints | Depends on | Existing plan link |
| :--- | :--- | :--- | :--- |
| **B1. `tillr-gate checks --offer` cheap-check selector** | Add `--offer` flag to `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) selecting `tier: "fast"` checks by default with optional `"offer": true \| false` overrides ([`OQ-OCH1`](../reference/tillr-offer-checks.md#OQ-OCH1)) matching `--scope-to-change`; preserve evidence caching and `checkresult` classification. | None | Built (`85cff693`, `7cf18b14`, `5151a154`); graduated to [`tillr-offer-checks.md`](../reference/tillr-offer-checks.md) |
| **B2. Pre-verify cheap checks (`tillr-run offer-check` + drain backstop)** | Wire `tillr-run offer-check` into `land` (`claude/landing.go`, `native/ending.go`, `backends/pi/land.ts`) recording `run.offer-check` with zero gate refusal counting (built in `b9207e3f`), and add the pre-verify backstop in the workflow transition ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), which runs the same `tillr-run offer-check` command ([`D-VRS4`](#D-VRS4)) and routes failures back to `build` before `verify` (unbuilt). | B1 | In-session built (`b9207e3f`), graduated to [`tillr-offer-checks.md`](../reference/tillr-offer-checks.md); review evidence built; drain backstop unbuilt, planned as [Task s2](./shortening-verify-rounds-plan.md#task-s2-wire-pre-verify-cheap-checks-in-tillr-run-offer-check-and-drain-backstop) |
| **B3. Worktree-free rebase tree-equivalence helper** | Add `RebasePreservesTree` and `InferPreUpgradeJudgedBase` in [`tools/tillr-drain/internal/joinmerge/`](../../tools/tillr-drain/internal/joinmerge/) with unit tests for single-commit, multi-commit, same-file disjoint-hunk, chained-rebase, pack-mirror-only, and tampered-tree cases. | None | Built (`d90a0b77`); graduated to [`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md) |
| **B4. Verifier judgment carry-over across clean loop rebases** | Add `JudgedBase` and run pins; carry passing `JudgeReceipt` across `preRebaseRepairedTrunk`, `repairMirrorOnlyConflict`, and `rebaseCandidateOntoTip` in `Loop.judgeCandidate`, `Loop.checkJudgeForLanding`, `bindSavedJudge`, `Loop.recordLandedJudge`, and `Loop.settleJudgeFailure`. | B3 | Built (`d24bb8f0`); graduated to [`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md) |
| **B5. Escalate twice-refused unfixed criterion to `design` and retire operator `verify-triage` hold** | Update `collectVerifyFeedback` ([`tools/tillr-drain/drain/verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go)), `appendRefusal` ([`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go)), and [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) to route consecutive `not-done` + `"not-fixed"` criteria (with or without snapshot change) automatically to `design`. | None | Built (`cb7ddf2e`) |
| **B6. Pre-verify and refusal-time `S1` split call across all item kinds** | Measure `MeasureCandidateSize` before `verify` on unjudged first candidates (and on `RefusalVerifyNotDone`/`RefusalGate`); remove the `requestWordsFor == nil` and `repeatedFinding != ""` gates in `verifierSplitCall` ([`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)) while respecting `S1AnsweredNoSplit`. | None | Built (`360f76a7`); [`tillr-item-split.md`, Slice 8](./tillr-item-split.md#14-the-build-in-slices-that-each-land-alone) |
| **B7. Post-settlement mechanic/design router for `distinct_failing_causes` and `non_converging_refusals`** | Wire `DistinctFailingCauses.Held` (`>= 4`) and `NonConvergingRefusals.Held` (`>= 5`) into post-settlement planning in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) to dispatch `SeatMechanic` (or `design` fallback) automatically. | None | [`tillr-mechanic-escalation.md`](./tillr-mechanic-escalation.md) |

Passing in-session results are now recorded and shown to candidate review nodes
(`b879fd64`) by
[`review-recorded-verification-evidence.md`](./review-recorded-verification-evidence.md);
that evidence does not itself run the missing B2 drain backstop.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-VRS1"></a>`D-VRS1` | Designer's decision (from the 2026-12-01 request; the owner may overturn): run the offer-check policy before `verify` via `tillr-gate checks --offer --scope-to-change` (default fast declarations plus explicit `offer` overrides, in-session inside `land` for `call-suspends` harnesses and at the `build -> verify` drain transition as backstop), reuse loop-owned passing `scope: "tree"` evidence when available, and never convict on `unknown`. | 2026-12-01 (inventory audited 2026-12-22) | [Section 2](#2-point-1-cheap-gate-checks-run-before-the-verifier-d-vrs1) | Partly (`B1` in `5151a154` and in-session `B2` in `b9207e3f` built and graduated to [`tillr-offer-checks.md`](../reference/tillr-offer-checks.md); drain pre-verify backstop unbuilt) |
| <a id="D-VRS2"></a>`D-VRS2` | Designer's decision (from the 2026-12-01 request; the owner may overturn): after a clean loop-made rebase (`preRebaseRepairedTrunk`, `repairMirrorOnlyConflict`, or `rebaseCandidateOntoTip`), carry the completed passing `JudgeReceipt` over using worktree-free `joinmerge.RebasePreservesTree` and run only the landing gate on `(new_base, prepared_tree)`; neither command replay nor verify-from-scratch runs unless the rebase conflicted on non-mirror paths or invalidated the receipt. | 2026-12-01 | [Section 3](#3-point-2-after-a-rebase-carry-passing-judgment-over---neither-command-replay-nor-verify-from-scratch-d-vrs2) | Yes (`B3` in `d90a0b77`, `B4` in `d24bb8f0`; graduated to [`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md)) |
| <a id="D-VRS3"></a>`D-VRS3` | Designer's decision (from the 2026-12-01 request; the owner may overturn): escalate automatically inside tillr without paging the owner or holding on the operator when (A) the same criterion is refused in two consecutive verify rounds with an earlier finding marked `"not-fixed"` (regardless of snapshot movement), (B) a first candidate exceeds `S1` (`> 27` files or `> 1,200` added lines excluding derived pack-mirror paths) across any item kind before verify or at refusal, or (C) `distinct_failing_causes >= 4` / `non_converging_refusals >= 5` holds at refusal settlement. | 2026-12-01 | [Section 4](#4-point-3-signals-that-escalate-to-design-or-split-with-no-page-to-the-owner-d-vrs3) | Partly (`B5` in `cb7ddf2e`, `B6` in `360f76a7`; `B7` unbuilt) |
| <a id="D-VRS4"></a>`D-VRS4` | Designer's decision (answering a build conflict on Task s2; the owner may overturn): the drain backstop runs the existing `tillr-run offer-check` command with `TILLR_RUN_ID` removed, and records a failure as `RefusalVerifyNotDone` with no verifier feedback. Rejected: calling `tillr-gate` directly from the drain, which would need a second copy of the verdict decoding and of the no-verdict, timeout and disk-space handling; and `Loop.settleTrunkAlreadyRed` for attribution, which can rebase the lane or hold the item before `verify`. | 2026-12-25 | [Section 2.2](#22-where-cheap-checks-execute-and-why-two-seams-work-as-one) | No |
