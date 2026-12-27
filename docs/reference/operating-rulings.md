---
title: "Operating rulings: standing owner policy for running the drain"
status: accepted
stage: CURRENT
verified: 2026-12-18
tags: [tillr, operating, rulings, whale, policy, reference]
summary: "Standing owner rulings that govern how the whale operates tillr, prioritizes the queue, manages capacity and alerts, and keeps tillr core language-agnostic. Each entry states the ruling, when it was settled, and what enforces it today."
---

# Operating rulings

This page holds the standing owner rulings that govern operating `tillr` in this repository.
Design-specific open-question answers live in their owning documents under `docs/design/`;
landing-transaction invariants live in [Landing principles](../design/landing-principles.md);
decision and judgment authority lives in [Authority, not approval](./authority-not-approval.md).

Nothing durable should live only in a session scratchpad outside this repository. When the owner
states a standing rule in chat, record it here (or in the owning design doc) and commit it.

---

## 0. Core architecture and decision principles

### 0.1 Correctness vs. efficiency seat routing
*Settled 2026-12-18.* Classify every decision and workflow step in `tillr` by whether it affects correctness or only efficiency. Heuristics for efficiency (such as item splits, `split-call`, and routine triage) do not need expensive seats; route them to cheap seats such as `plan` or fast budget models. Decisions that govern correctness need expensive seats and strong proof.

### 0.2 Speed and ceremony parity with isolated subagents
*Settled 2026-12-09.* Work done inside `tillr` should feel no slower or more ceremonial than work done directly by an isolated subagent. Keep durable tracking and real efficiencies; strip unnecessary ceremony such as redundant scout passes on already-scoped work, sticky freezes after trunk recovers, and overly heavy pre-merge gates.

### 0.3 Pooling, file churn, and CPU oversubscription
*Settled 2026-12-09, updated 2026-12-10.* Eliminate file churn first and I/O second by pooling and reusing worktrees, dependency trees, and caches rather than throttling CPU. Err toward CPU oversubscription: 2x to 10x oversubscription affects single-task latency, not total throughput. Never back off AIMD lanes on moderate CPU PSI when memory PSI, I/O PSI, and throughput are healthy. Measure and report gate speed strictly in load-invariant CPU time.

### 0.4 No arbitrary short timeouts
*Settled 2026-12-18.* Keep worker wall timeouts at least 45 minutes. Never lower worker defaults back to 15 minutes: short timeouts waste finished work. Use generous hang-only timeouts (15 to 20 minutes) for benchmarks and report actual wall time.

### 0.5 Benchmarking rigor
*Settled 2026-12-18.* Refer to `tillr-trace` backtesting as "benchmarking". Pre-filter unreplayable cases before running, audit every transcript directly to verify rubrics, and report real USD cost alongside subscription-amortized USD where applicable. Describe GitHub Copilot as pay-per-token only, never request-billed.

### 0.6 Prompt-cache-aware pause compaction
*Settled 2026-12-09.* Before a lane pauses for longer than the 5-minute prompt-cache TTL, prefer running a cheap warm-cache compaction or writing a concise resume brief while the cache is still hot, so resumption avoids a cold cache-write.

---

## 1. Operating the whale

### 1.1 The whale is optional: abolish `operator_next`
*Settled 2026-12-02, strengthened 2026-12-03.* **The whale is optional.** Steady-state drain
activity, including automatic `tillr-roll` upgrades, routine full-lane dispatch declines, and
resolved transient noise, must not wake or involve the whale. The whale is for exceptions, not
the common path. Whale-for-exceptions is itself only a stopgap until `tillr` hits stability,
after which the whale is **only the interlocutor** between the owner and `tillr`.

- **No `operator_next` category:** Remove `operator_next` entirely. Every routine lifecycle or
  machinery hold (`run-link-missing`, `settle-failed`, `resume-failed`, `judge-unreadable`,
  `stage-failed`, `infrastructure-repeat`, `boundary-scope-escape`, etc.) must be settled inside
  `tillr` (automatic drain recovery, mechanic/builder/design seat) rather than stopping and
  waiting for an operator CLI command. Only genuine owner product/policy decisions wait on the
  owner (`owner_waiting`).

*Enforced by:* convention today; being codified by
[Whale operating model and alert escalation](./whale-operating-model-and-alert-escalation.md),
[Alert deduplication and reminder lifecycle](./tillr-watch/alert-dedup-and-reminder-lifecycle.md),
and in-place `tillr-watch wait` re-exec on `tillr-roll`.

### 1.2 Proactive ongoing queue prioritization
*Settled 2026-12-01.* The whale continuously prioritizes and reprioritizes the queue without
waiting to be asked. Stability, reliability, trunk health, test-speed, doc graduation, and
owner-ruled backlog items stay ahead of routine feature slices.

*Enforced by:* operator convention.

### 1.3 Throughput over latency
*Settled 2026-11-25.* The owner values total drain throughput over single-item latency. When
scheduling trades how soon one candidate lands against how soon the whole queue lands, choose
total throughput: keep eligible lanes busy, including while a named trunk check is red. A
separately invoked release stabilization hold is not an automatic response to a red check.

*Enforced by:* parallel candidate gates without a cross-run lock
([Gate test capacity](./gate-test-capacity.md)), removal of pre-dispatch
`shared-path-held` serialization, and removal of the global `fixerOpen` ordinary-dispatch freeze.

### 1.4 Standing restart authority and lane-target sanctity
*Settled 2026-11-25, updated 2026-12-01.*

- **Hand restarts:** The whale has standing permission to restart the keeper or loop whenever a
  restart clears a jam or picks up a critical build.
- **Lane targets:** Never lower an owner-set lane target without asking. Lane targets are set with
  `tillr-drain scale` and held in machine-local `.tillr/state.db`.

*Enforced by:* saved `ordinary_lanes` and `express_lanes` runtime targets in `.tillr/state.db`,
plus operator convention. See [Machine-local lane counts](./tillr-machine-local-lane-counts.md).

### 1.5 Direct-fix threshold and debt-mode triage
*Settled 2026-12-02.* The default rule (*"file a queue item instead of hand-fixing"*) applies
when the drain is healthy. When the drain's own machinery is jammed or deep in debt, apply two
rules:

- **Direct-fix threshold:** The whale fixes directly on `main` (with a failing-first regression
  test, `just pack-sync`, and `just tillr-roll`) instead of filing and waiting when **all three**
  hold:
  1. The bug is actively jamming the drain's own feedback loop (livelock, broken self-roll,
     settlement loop, stuck trunk fixer, or alert storm waking the whale).
  2. The fix is small and locally verifiable (targeted test passes in under 30 seconds).
  3. Queuing it would burn more time or noise than fixing it directly.
  Everything else (features, multi-file refactors, design work, non-blocking bugs) goes through
  the queue.
- **Debt-mode triage:** When the queue is already deep in debt, link alerts and failures to the
  existing structural item for that failure class instead of piling on narrow symptom tickets.
  File a new item only for a genuinely new root-cause class. If the whale has to direct-fix the
  same class of machinery bug twice, stop patching symptoms and prioritize the structural fix.

*Enforced by:* operator convention.

### 1.6 Kill obsolete red heavy proofs immediately
*Settled 2026-12-02.* Never wait for an in-flight after-merge heavy proof (`--tillr-heavy-proof`)
to finish when it is proving an older pre-fix commit that is already known to fail because a fix
has landed on `main`. Terminate the stale heavy-proof process immediately (never a `tillr-run`
worker) instead of waiting for it to finish; canceling does not authorize launching a replacement
proof.

*Enforced by:* operator convention (until `tillr-drain` cancels superseded red heavy proofs
automatically).

While the last completed heavy proof is red, neither elapsed time, commit count, nor manual request
can trigger another full heavy proof while any check from that red proof lacks landed passing
evidence. Wait until landed fixes prove every check that failed in that record green. Canceling an
obsolete pre-fix proof never authorizes launching a replacement full suite on a timer, commit count,
or manual request. Release stabilization is an explicit opt-in stage (Stage 2 of release mode), not
automatic red-trunk policy.

### 1.7 Interrupt-driven dispatch scope
*Settled 2026-12-07.* When operating in interrupt-driven ticket mode, the whale configures
`dispatch_intake_sources` via `tillr-drain dispatch-scope --interrupt` (`request`, `idea`,
`comment`, `doc-triage`). On each `Plan` pass, the planner computes a fixed-point admitted set:
non-terminal items matching those sources plus safety repairs (`fixer-*`, `defect-*`,
`flaky-repair-*`, `heavy-repair-*`, `remote-sync-*`, and release-stabilization items, excluding
`slow-check-*`) form the seeds, and the closure transitively pulls in upstream `item_edges`
(`blocked_by` and `after`) prerequisites (including roadmap `sync-design`, `sync-plan`, and
`sync-block` items needed to deliver an admitted item) as well as downstream `item_splits`
children and `item_followups` targets of admitted items. Unreferenced roadmap items, splits of
paused roadmap parents, and `slow-check-*` drift items remain `parked` under `intake-source-paused`
unless `generated` is explicitly added.

- **Idle berths with paused roadmap work are healthy:** While `dispatch_intake_sources` excludes
  roadmap doors, zero active workers with zero in-scope ready items is the intended steady state,
  not an idle-berth defect, and the whale waits on `flapboard watch` and `tillr-watch wait`
  for external tickets or harbor faults rather than unpausing or draining the general roadmap.
- **Triage stays mediated until enabled:** Inbound external tickets are triaged by the whale into
  `tillr-item request` / `tillr-item idea` items and updated upstream upon landing (until an
  automated bridge is enabled).

*Enforced by:* `tillr-drain dispatch-scope`, `dispatch_intake_sources` in `drain_runtime_config`,
the `intake-source-paused` hold rule (`parked`), and whale operating convention.

### 1.8 Hard three-attempt ceiling and idle timer spin-down
*Settled 2026-12-07, updated 2026-12-18.* Never let any item spin past roughly three attempts without intervention: stop, diagnose the root cause, then fix the blocker or finish and land cleanly. Spin down recurring 30-minute check-in timers whenever the queue is empty and no lanes are active, keeping only event-driven watchers.

### 1.9 Spend circuit breakers route to the whale, not the owner
*Settled 2026-12-19.* Circuit breakers for unmitigated spend, such as conflict-design answer and check loops, are required. When a circuit breaker or repeat-retry hold trips, it routes to the whale, not the owner. The whale resolves it directly and without waiting: overrule an unreasonable judge, land manually, retry, or split and retry. This supersedes the owner-stop part of [`OQ-DR2`](../design/tillr-diff-review.md#decision-ledger) for tripped breakers. Owner, verbatim, 2026-12-19: "Not sure what decisions you're asking me before, but in general, yes, circuit breakers for unmitigated spend are a great thing, but it doesn't have to go back to me, the owner, to figure out how to proceed. Like, it should be obvious. Either the judge is being crazy and we need to overrule something, we need to land. And manually, we need to retry, or we need to split and retry. One of those is gonna get through it, and I want you to do that without waiting for me. I never add anything useful to these situations."

---

## 2. Queue, roadmap, and documents

### 2.1 `## Icebox` is strictly owner-only
*Settled 2026-12-01.* The `## Icebox` section of [the roadmap](../roadmap.md) is
exclusively for items the owner explicitly parks there. Workflows, scouts, and the whale must
never auto-place new or scouted designs in `## Icebox`.

*Enforced by:* `config/tillr/workflows/scouted-design@v1.json`,
`config/tillr/workflows/design-from-scouts@v1.json`, and operator convention.

### 2.2 Keep `tillr` core language-agnostic and markup-light
*Settled 2026-11-27 and 2026-12-01.*

- **Language-agnostic core:** Do not add language-specific logic to `tillr` core programs.
  Repository-specific refactors, lints, and package splits belong in consuming repositories;
  `tillr` provides generic adapters, test-runner hooks, and profiling/budget primitives.
- **Markup-light design docs:** Design documents must not fill with custom metadata or require
  one specific writing skill. `tillr` must work with plain design documents; an unanswered open
  question holds only the steps that depend on it.

*Enforced by:* design review and `tools/tillr-item` / `tools/tillr-gate` architecture.

### 2.2a Open-question gate for design documents
*Settled 2026-12-02.* Nothing requires a design document to have open questions; **zero OQs is a
valid and preferred outcome** when standing rulings and standard engineering practice already decide
the design.

- **Do not re-ask settled rulings:** When a standing principle (such as Principle Zero / `R-OD1`,
  generic language-agnostic core, convention over configuration, or no silent fallbacks) decides an
  option without contradiction, apply it directly instead of escalating an OQ whose alternative
  violates that principle.
- **Do not escalate standard engineering:** Well-established operational mechanics (such as bounded
  exponential backoff probing for transient external outages) do not require an owner OQ.
- **Escalate genuine product calls and real contradictions only:** Open an OQ only when there is a
  true unresolved product/policy choice, or when two standing rulings genuinely contradict each
  other in the document's concrete context (in which case state the exact contradiction).

*Enforced by:* design review and design-seat prompts.

### 2.3 Edit items in place and publish only proved commits
*Settled 2026-11-25 and 2026-11-27.*

- **Publish mode (`[push] what`) clarity:** Support explicit push modes `after-land` (push after
  every landing, with guarantee strength governed by pre-gate settings) and `after-post-gate`
  (push after a heavy post-gate run passes), with no legacy `green` alias. This repository uses
  `after-land`.
- **Hand-made trunk commits must work:** Direct human commits on `main` are a core requirement
  and must never jam the drain (the drain accepts a trunk tip that moved outside `tillr-land`).
- **In-place edits:** Items should be editable in place at any stage short of `landed`, notifying
  running workers rather than forcing close-and-refile cycles.

*Enforced by:* `tools/tillr-drain` publish-green path and `tillr item apply` / amendment machinery.

### 2.4 Companion plans are general advice: no design-blob restamping
*Settled 2026-12-03.* Companion implementation plans (`docs/design/<topic>-plan.md`) are
**general advice** where agents record implementation ideas and details as they design, **not**
a strict audited chain of evidence. Implementers can fill in details as they go.

- **No restamping machinery:** Do not track design-doc git blob SHAs (`Design stamped at`) or
  dispatch restamp/reconcile runs when a design doc changes (such as link rewrites or
  graduations).
- **Update in place, planner as last defense:** Whatever edits a design document should update
  the companion plan in the same change when relevant; the `plan` seat serves as the last
  defense on plan quality without extra stamp-verification machinery.

*Enforced by:* design review; removal of `planStampPattern` / `companionPlanCurrent` blob-SHA
checks in `tools/tillr-drain` and `tools/tillr-item`.

### 2.5 Roadmap-governed priority (roadmaps optional)
*Settled 2026-12-03.* Roadmaps remain strictly optional: when `[sync] roadmaps` is not configured,
every item is store-ranked via `tillr-item rank`. When `[sync] roadmaps` is configured:

- **Roadmap-backed items:** Every `sync` derives deterministic ranks in a dedicated middle band
  (`r-00010`, `r-00020`, …) from top-to-bottom roadmap order (with zero writes when order is
  unchanged). `tillr-item rank` (and UI rank controls) refuses manual rank edits on roadmap-backed
  items, directing callers to reorder the roadmap file instead so priority never drifts and
  survives ephemeral store resets.
- **Non-roadmap items:** Items not linked to a roadmap (`item-request-*`, `fixer-*`, `slow-check-*`,
  `defect-*`) remain freely rankable above (`< "r-"`), below (`> "r-"`), or anchored before a
  roadmap item (recomputed alongside that roadmap item on `sync`).

### 2.6 Consumer ticket priority and tracked open questions
*Settled 2026-12-18, updated 2026-12-19.* High and critical consumer tickets jump strictly above internal roadmap work, with normal consumer fixes right behind them. Design and policy questions route to contextualized `OQ-*` open questions in the owning design document and hold only on `question-open`. External resource or access waits route to named outside-condition holds or drain and whale handlers that identify the resource (see [Outside-condition holds](../design/tillr-outside-condition-holds.md)). Never emit `conflict-owner` or `obstacle-owner`, including as an access fallback. See [Authority, not approval](./authority-not-approval.md).

### 2.7 Express is for exceptional repairs only
Use express only to fix a breakage that cannot wait for ordinary capacity, such as broken trunk
or another critical failure. For normal prioritization, change the roadmap or queue order.

*Enforced by:* `tillr-item request` files ordinary work unless the filer passes `--express`.
Generated trunk fixers (`fixer-main-*`) still file express. Filers are responsible for using
`--express` only for exceptional repairs.

---

## 3. Verification, trunk health, and alerts

### 3.1 Pre-gate budget dividing line and flake-only auto-disable
*Settled 2026-12-03 (superseding the 2026-12-01/02 after-merge-only and unconditional-disable posture).*

- **Pre-gate budget as the dividing line:** Configure a load-invariant CPU-time pre-gate budget in
  `config/tillr/gate-policy.json`. Changed-package unit and integration checks within the budget
  run **pre-merge** before landing. Suites explicitly marked `post-merge` (such as cross-binary
  end-to-end scenarios) and over-budget unit/integration packages run after merge; over-budget
  unit/integration packages trigger automatic budget-pressure profiling and deduplicated speed-up
  items (and may pause ordinary work on that package) until they fit back under the pre-gate line.
- **Flakes are identified by judgment (pre-gate, post-gate, and by workers):** Do not
  unconditionally disable failing tests on trunk proof. A test is quarantined as a flake only when
  judgment, inspecting the failing test against the change at hand, finds it reasonable that the
  change could not have caused the failure, just as a human engineer would. This judgment applies
  both **pre-gate** and **post-gate**, and **implementation workers** may raise a flake claim with
  evidence when an unrelated test fails during their run. Quarantine remains bounded by a
  blast-radius and global cap (e.g., at most 3 failing tests per proof run); multi-test or
  change-caused regressions refuse the candidate pre-gate, and post-gate regressions route to
  deduplicated targeted fix-forward repair items (`heavy-repair` / `fixer-main-*`) rather than
  automatic trunk revert. *(Amended 2026-12-22: automatic post-gate trunk revert and inline
  historical bisection (`HeavyRunner.FindFirstRed` / `SearchFirstRed` / `culpritLandingAttribution`)
  are removed; with per-check targeted green and fast fix-forward repairs, auto-revert created
  false-positive revert storms and stranded waiters, and inline bisection stalled rolling trunk
  proofs for hours. Route post-merge failures exclusively to targeted fix-forward repairs at `HEAD`
  or flake quarantine, keeping read-only decoding of historical `drain.revert` events for store
  compatibility and keeping explicit operator/mechanic-gated `revert-landing` distinct from
  automatic dispatch.)*

- **Heavy tests run on a schedule/commit threshold and stay out of trunk red/green:** Explicitly
  `post-merge` heavy suites run on a repo-configured schedule or commit-count threshold (here:
  every **2 hours or 30 landings**, `interval_minutes: 120, commit_threshold: 30`) rather than
  gating trunk red/green. In normal operation, heavy-suite failures are repaired best-effort
  (deduplicated repair items) alongside ordinary work without declaring trunk red or blocking
  other lanes.
- **Pre-gate vs. post-gate and per-lane CPU accounting:** Track load-invariant CPU time spent on
  pre-gates vs. post-gates so we can compare their cost directly, and track CPU time spent by each
  lane broken down by rough activity category (builds, pre-gate, post-gate, agent, staging/git).
- **Release mode (v1: stop-at-priority cutoff + hold trunk merges while stabilizing):**
  - **Stage 1: Release cutoff (`--stop-after <item-id|rank>`):** Support naming a priority cutoff
    (via CLI/store setting, and structured to accept an optional roadmap release marker once
    releases are added to the roadmap format). Ordinary feature work at or ahead of the cutoff
    builds and lands normally; ordinary feature work past the cutoff is held from dispatch (`why` /
    `tillr-view` shows *"held behind release cutoff"*), while ad-hoc requests ranked ahead of the
    cutoff, fixers (`fixer-*`), and defects (`defect-*`) continue through normally.
  - **Stage 2: Stabilization:** Hold new ordinary merges to trunk while running the heavy gate and
    landing only stabilization fixes until the heavy gate passes cleanly (v1 holds merges rather
    than landing to a separate branch).

*Enforced by:* `config/tillr/gate-policy.json`,
[Load-invariant test budgets and slowness profiling](./load-invariant-test-budgets-and-slowness-profiling.md),
and [Landing principles](../design/landing-principles.md#17-disable-a-flaky-check-file-its-repair-and-count-it-neither-green-nor-blocking).

### 3.2 Load-invariant test budgets and machine-readable profiling
*Settled 2026-12-01.* Never fail a candidate gate due to host CPU contention or wait for a quiet
machine. Account for test cost in load-invariant terms and emit machine-readable slowness profiles
so builders and the whale can fix slow tests structurally.

*Enforced by:*
[Load-invariant test budgets and slowness profiling](./load-invariant-test-budgets-and-slowness-profiling.md)
and `config/tillr/gate-policy.json` (`test_budgets`).

### 3.3 Alerts link to items and force investigation
*Settled 2026-12-01.* Fixable alerts auto-file a deduplicated queue item and stay quiet until the
item completes, stalls, blocks, or the fault recurs. Resolved episodes that were never
investigated still route into deduplicated auto-filed items so nothing disappears silently.
Meta-alarms escalate out of band.

*Enforced by:*
[Alert deduplication and reminder lifecycle](./tillr-watch/alert-dedup-and-reminder-lifecycle.md)
and [Whale operating model and alert escalation](./whale-operating-model-and-alert-escalation.md).

### 3.4 Lane workers always have an "out"
*Settled 2026-12-01.* When a lane worker discovers outside work, it has two explicit choices:
`surface-and-continue` or `surface-and-block-self`, with no numeric filing cap. Reports batch to
a triage agent after the originating item finishes so triage deduplicates and files into the
triage queue.

*Enforced by:* [Worker outside work](./tillr-worker-outside-work.md).

### 3.5 Fake-driven testing and native backend boundaries
*Settled 2026-11-27.*

- Every `tillr` workflow and backend mechanism must be testable end-to-end with scripted fakes in
  an isolated throwaway world.
- The native agent backend supports Bedrock and Copilot by borrowing auth from the running `pi`
  process (no separate login flow), while keeping the `pi` backend supported long-term.

*Enforced by:* `tools/tillr-scenario` and the native backend design/implementation.

### 3.6 Conflict and obstacle routing without owner holds
*Settled 2026-12-04, updated 2026-12-19 to supersede the prior owner rung; generated-hold revalidation added 2026-12-26.*

- **Every conflict and obstacle has a fixable next path:** A conflict citing only designer decisions
  (`D-*`, `authority: "designer"`) goes directly to the design seat. Genuine owner-decision
  conflicts, including verbatim `R-*` owner rulings or unresolved product choices, first go to the
  design seat to amend the owning design and author a contextualized `OQ-*` open question with the
  decision, alternatives, and consequences. The item then waits in Vantage only on `question-open`.
- **Mechanical failures never become owner decisions:** Infrastructure, access, missing-document,
  repeat-contradiction, and other machinery failures route to a typed drain-handled reason or a
  deduplicated repair item with an observable release condition. New conflicts never route to
  `conflict-whale`; retain its hold rule and rendering only to read historical rows. Generated
  rows such as `defect-*`, `slow-check-*`, and `heavy-repair-*` must be revalidated against the
  current generation. If the row's exact check or reproduction passes on current `HEAD`, retire
  that row instead of leaving it in a legacy `conflict-whale` hold.
  `conflict-owner` and `obstacle-owner` are retired hold reasons and must have no live emitter.
- **Owner ruling, verbatim:** "Yes, let's get rid of conflict owner. Let's get rid of obstacle owner. Whatever tries to blame it on me with no path for me to fix it, figure out how to get every single one of those paths into an open question on the roadmap. Like, there is no other choice &#8212; like if you think that it needs to go to the owner, it must go to the roadmap. There isn't a way to say otherwise."
- **Complete state-and-transition diagram with a named executable handler for every non-terminal
  state:** We must know every item, conflict, and hold path well enough to draw one clear diagram
  of all states and transitions and directly name the live handler (`drain`, `worker`, `designer`,
  or `whale`) for every non-terminal conflict or obstacle state. A committed open question remains
  a `question-open` Vantage hold, not an owner conflict hold. No non-terminal state may declare a
  prose-only `drain` mover without a verified executable transition in `tillr-drain loop`.

*Enforced by:* [The escalation ladder](../design/escalation-ladder.md),
[Whale operating model and alert escalation](./whale-operating-model-and-alert-escalation.md),
and `tools/tillr-drain/contract/holds/hold-rules.json`.

### 3.7 Direct-execution parity (zero unnecessary ceremony)
*Settled 2026-12-09.* **Work done inside `tillr` must look no different in speed and directness
than work done directly by an isolated subagent.** Keep tracking, verification, and real
efficiencies; strip ceremony that only adds latency without raising quality:

- Skip redundant pre-worker `filing-read` scout passes when an item already names concrete file or
  symbol targets or links a settled spec; go straight to `build`.
- Auto-release `tooling-defect` item blocks as soon as trunk advances and the previously failing
  check passes on `HEAD`.
- Cancel or supersede stale-base gate supervisors once trunk moves past a broken base instead of
  letting them burn gate slots and trigger base-replay acquittals.
- Keep pre-merge gating tight and package-targeted (seconds, not minutes), pushing slow/broad
  checks post-merge.

*Enforced by:* [Proportionate ceremony and drain velocity](../design/proportionate-ceremony-and-drain-velocity.md)
and the drain direct-execution parity work on `docs/roadmap.md`.

### 3.8 Time Goodput, decentralized AIMD lane control, and warm-cache pre-pause compaction
*Settled 2026-12-09.* Optimize lane concurrency for **Time Goodput** alongside Spend Goodput,
accounting for 100% of lane wall time across productive landed work, queue/contention wait,
5-minute prompt-cache TTL expiry, and rework:

- **Decentralized multi-jail AIMD controller:** Multiple independent `tillr` jails share one host
  with zero cross-jail coordination. Each jail regulates its own lane target with local
  delay-based AIMD (additive increase `+1` per 30s cooldown when headroom holds; multiplicative
  decrease `x0.75` when real contention rises). Err strongly on the side of CPU oversubscription:
  2x to 10x CPU oversubscription affects individual task latency, not aggregate throughput, and
  individual task latency does not matter here. Keep memory PSI (`<5%` headroom, `>=15%`
  congested) and I/O PSI (`<5%` headroom, `>=15%` congested) rails protective against thrashing,
  while keeping CPU PSI permissive (`<85%` headroom, `>=92%` congested) so moderate CPU pressure
  does not collapse ordinary lanes while memory and I/O are healthy. Host cgroup `cpu.weight`
  sets inter-jail priority and each jail converges naturally to its weighted fair share.
- **Cache-TTL-aware gate priority:** In the gate semaphore, boost waiting lanes whose last LLM
  turn is approaching the 5-minute prompt-cache TTL (`>3m` elapsed) so local queueing does not
  push warm sessions over the cold-cache cliff.
- **Warm-cache pre-pause compaction / resume brief:** Whenever a lane is about to pause longer
  than the 5-minute prompt-cache TTL (waiting on an owner question, prerequisite, long gate, or
  AIMD step-down), spend one cheap warm-cache turn while the cache is still hot to compact or
  emit a concise structured resume brief (~2k tokens) so resuming later avoids a 100k+ token
  cold cache-write.

*Enforced by:* `tools/tillr-drain` gate semaphore and adaptive lane controller, `tillr-view`
Time Goodput telemetry (coordinated with the `dotfiles` footer).

### 3.9 No tillr leakage into repository documents
*Settled 2026-12-13.* **Tillr must not leak in any way into a repository's tracked documents.** No `<!-- tillr:... -->` HTML comment markers, no tillr-specific directives, no tillr item IDs, and no external tracker IDs may be written into or required inside a repo's Markdown files. Tillr is optional tooling; the only reason `tillr` appears in documents in this repository is that this repository *is* `tillr`.

Inbound roadmap edits are made directly by the whale after judgment (never via blind external-ticket automation), and external coordination uses `origin-watch` without embedding any tillr markers or tracker IDs in repository documents.

*Enforced by:* `tools/tillr-bridge/originwatch` and [Headless roadmap sync](../design/headless-roadmap-sync.md).

### 3.10 Every alarm names its responder, or it is not an alarm
*Settled 2026-12-19.* The owner's words:

> "For every alarm that we can fire, we need to name exactly what the next step is on that: what agent, with what instructions, and what authority is going to do what. If we cannot name that, we should not have the alarm."

An alarm kind that cannot name the agent that acts next, the instructions it follows, the
authority it acts under, and the concrete action it takes is retired or converted into one that
can. Waiting for the next success is not a responder.

*Enforced by:* not yet built. [Alarm responders](../design/alarm-responders.md) specifies the
responder record for the alarms in `tools/tillr-drain/alarms` and the test that refuses an alarm
kind without one.

### 3.11 Narrow automatic stale-base restaging
*Owner ruling, 2026-12-26; narrow amendment to [`D-OD22`](../design/operator-decisions-inside-tillr.md#D-OD22).*

Permit one typed, proof-backed, clean two-phase automatic `restage-lane` mechanic for stale-base
recovery only when all existing refs and worktrees are preserved and verified clean. Any dirty,
ambiguous, or conflicting case escalates to the operator. There is zero unattended destructive
fallback. The resumed work still passes through the ordinary gate and landing.
*Enforced by:* `restageHeldStaleBases` in `tools/tillr-drain/drain/stale_base.go`, which runs at most
once for an item until someone other than the drain authorizes a retry.
