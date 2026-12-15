---
title: "Tillr state of the world: December 15, 2026"
status: accepted
tags: [research, reliability, state-of-the-world]
---

# Tillr state of the world: December 15, 2026

**Point-in-time record, not a roadmap or current plan.** This preserves the 24-hour review
delivered at 17:36 UTC on December 15, 2026. Later changes and results are not reflected.
Use the [roadmap](../tillr/roadmap.md) for current priorities and the
[reliability campaign](../tasks/reliability-campaign.md) for active evidence and restart criteria.

---

## 🐋 Tillr — 24-hour campaign review

**December 14–15 · Manual reliability campaign · ⏸️ Paused**

We have made substantial progress on the underlying reliability of Tillr. We've also discovered that the verification infrastructure itself is a much bigger constraint than we originally understood.

My overall assessment: **we're considerably closer to a trustworthy Tillr, but we're not yet close enough to declare it safe to operate unattended.** We have also accumulated too much verified-but-unshipped work.

---

## 📊 1. The scoreboard

| Last 24 hours | Result |
|---|---:|
| 📝 Commits on main | **115** |
| 🛠️ Fix commits | **35** |
| 🧪 Test commits | **58** |
| 📚 Documentation commits | **16** |
| ✨ Feature commits | **4** |
| 📦 Commits through our last push | **94** |
| 🟡 Local commits ahead of origin | **21** |
| 🔬 Historical incidents calibrated | **18** |
| 🚨 Priority Flapboard reports selected | **20** |
| 🗺️ Additional roadmap entries audited | **53** |
| 📐 Original Statemap findings cleared | **24/24** |
| 🧬 Fuzz executions across five experiments | **414,000+** |
| 🤖 DeepSeek 1214 routes confirmed working | **4/5** |
| 🚦 Automated drain | **Stopped** |
| 🚀 Campaign changes deployed | **None** |

The commit counts are actual first-parent Git history, not estimates. They include test, documentation, integration and infrastructure work, not 115 separate defects.

#### Current delivery state

```text
Previously installed Tillr
        │
        ▼
  d552f7d07     🔵 Installed, drain stopped
        │
        │       Significant reliability improvements
        ▼
  eaa5a06d0     🟢 Our last campaign push
        │
        │       Upstream roadmap work reconciled
        ▼
  5cc70b70c     🟡 Local main, 21 commits ahead
        │
        │       Additional gate repairs
        ▼
  Working tree  🟠 Focused tests passed, not committed
        │
        │       More candidate repairs in isolated worktrees
        ▼
  Deployment    🔴 Not authorized or ready
```

There is a meaningful distinction between **work completed, work verified, work pushed, and work actually running**. We've done much more of the first two than the last two.

---

## 🗺️ 2. Campaign progress

These are my approximate engineering assessments, not mechanically calculated completion percentages. The scope expanded substantially as we investigated.

| Wave | Progress | Assessment |
|---|---|---|
| **A1** Historical calibration | 🟩🟩🟩🟩🟩🟩🟩🟩🟩🟩 | Original calibration complete |
| **A2** Baseline stabilization | 🟩🟩🟩🟩🟩🟩🟩🟨⬜⬜ | Original failures fixed; new issues |
| **B1** Ownership and dispatch | 🟩🟩🟩🟩🟩🟩🟩🟨⬜⬜ | Strong progress |
| **B2** Resources and recovery | 🟩🟩🟩🟩🟩🟩🟨⬜⬜⬜ | Several important gaps |
| **B3** Evidence consistency | 🟩🟩🟩🟩🟩🟨⬜⬜⬜⬜ | More false-success risks found |
| **B4** Non-Git conformance | 🟩🟩🟩🟩🟩🟩🟩🟩🟩⬜ | Nearly complete |
| **B5** Deterministic replay | 🟩🟩🟩🟩🟨⬜⬜⬜⬜⬜ | Foundation built |
| **B6** Fuzzing | 🟩🟩🟩🟩🟨⬜⬜⬜⬜⬜ | Inputs underway; schedules pending |
| **C1** Proof and audit | 🟩🟩🟩🟩🟩🟨⬜⬜⬜⬜ | Historical audit strong; expanded scope open |
| **C2** Controlled restart | 🟥⬜⬜⬜⬜⬜⬜⬜⬜⬜ | Blocked |

**Cross-cutting work:**

| Initiative | Status |
|---|---|
| 🛡️ Critical consumer fixes | Several verified candidates awaiting integration |
| ⚡ Gate performance and resource safety | Immediate bottleneck |
| 📐 Statemap liveness | Structural checks complete; runtime enforcement partial |
| 🧠 Context DAG | Separate initiative, not on the current critical path |
| 🔭 Quint formal modeling | Useful bounded experiments completed |
| 🎭 Provider rotation and performance reporting | Recorded as high priority; implementation pending |

---

## 🟢 3. What we've accomplished

### A1–A2 · Establishing a trustworthy baseline

We screened **420 historical subjects** and selected 18 incidents representative of the kinds of failures we need Tillr to withstand.

We didn't just add regressions. We classified what each safeguard actually guarantees.

| Guarantee | Incidents | Meaning |
|---|---:|---|
| 🟢 Structural exclusion | 9 | The invalid transition is prevented under documented assumptions |
| 🔵 Recovery | 6 | The failure can happen, but Tillr can recover |
| 🟡 Detection | 3 | Tillr recognizes the problem, but intervention may still be necessary |

That distinction is important. Detecting a failure isn't the same as recovering from it, and recovering from it isn't the same as making it impossible.

We also established where responsibility belongs:

| Layer | Incidents |
|---|---:|
| Tillr Core | 4 |
| Git-landing charter | 6 |
| Interaction between Core and Git landing | 8 |

**The largest category is the interaction between systems.** That strongly supports the decision to invest in realistic integration testing and deterministic replay rather than relying exclusively on unit tests.

The historical evidence is now documented, with an independent audit covering 44 tests and 66 links.

📄 [Reliability incident evidence](../tasks/reliability-incident-evidence.md)

---

### 🛡️ B1 · Ownership, dispatch and settlement

This has been one of the most productive parts of the campaign.

We've repaired or substantially strengthened behavior around:

- Owner holds appearing between planning and dispatch.
- Completion handoffs bypassing newly established holds.
- Stale workers releasing a successor's lease.
- Resumed candidates being reconciled before examination.
- Design reviews bypassing unresolved owner conflicts.
- Left-undone candidates advancing without an owner answer.
- Incorrectly shared repair budgets.
- Conflict restart and producer-return behavior.

The practical effect is that **a worker's historical authority is less likely to be mistaken for current authority**.

That matters whenever an item changes hands, a worker restarts, or the owner intervenes while work is already underway.

#### Remaining weaknesses

We are still finding circumstances where a valid ownership transition exists in one part of the system but is not recognized by another.

The most recent examples include:

- A verifier whose working directory is collected before it starts.
- A read-only reviewer group whose refusal is obscured by a paused sibling.
- A quota-paused run attempting to continue despite a changed dispatch scope.
- A newly staged runner potentially being treated as abandoned.

These aren't exotic edge cases anymore. Several have real consumer reports.

---

### ♻️ B2 · Resources, cleanup and recovery

#### Landed improvements

We've added protections for:

- Live child processes during directory cleanup.
- Landing worktrees during periodic collection.
- Pending checkouts during reader and gate handoffs.
- Concurrent item claiming and directory deletion.
- Successor leases during candidate reset.
- Missed cleanup notifications.
- Index publication while the drain is idle.
- Concurrent access to idle event counters.

One particularly significant change is the shared directory-ownership locking mechanism. Claiming work and collecting abandoned directories now coordinate through the same underlying locks, rather than relying solely on potentially outdated observations.

#### Wake-up reliability

We found several ways the drain could be idle even though useful work had become available.

| Wake source | Status |
|---|---|
| Document/index publication | 🟢 Fixed locally |
| Completion and collection fallback | 🟢 Landed |
| Trunk becoming green | 🟡 Verified candidate |
| Disk space becoming available after cleanup | 🟡 Verified candidate |
| Delivery/restart ordering | 🟠 Replay work underway |

For the disk-space case, the original regression failed **9 out of 9 times**. The replacement passed **12 out of 12**, and we strengthened it further after discovering that an intentionally broken notification path could initially survive the test.

That's a good example of the campaign working as intended: we're checking whether the tests would actually catch a regression, not merely whether they pass.

---

### 🧾 B3 · Evidence and false-success prevention

This may ultimately be the most consequential area.

A system that gets stuck is frustrating. A system that incorrectly claims to have completed work is much more dangerous.

We have made progress on:

- Settling split findings and holds only once.
- Preventing stale settlement from charging spend again.
- Distinguishing mechanical repair from actual approval.
- Preserving the relationship between a gate verdict and the candidate it verified.
- Testing landing recovery after another item advances trunk.
- Ensuring fault clearance precedes repository landing.

#### 🚨 Important discovery: existing receipts can be too permissive

We reproduced cases where a prior landing receipt associated with the same run could incorrectly cause the current candidate to be considered landed.

The original implementation falsely completed cases involving:

- An early rather than final publication.
- A stale candidate head.
- A stale base.
- A publication no longer reachable from trunk.

A more rigorous, rewrite-aware repair now passes focused verification. It checks candidate identity, original proof, rewrite continuity and actual reachability.

**This is exactly the sort of defect worth fixing before restarting the drain.**

There is also a separate unresolved question about whether a criterion verdict from an earlier execution can improperly satisfy a later execution when its input changes but its criterion text does not.

We demonstrated that enforcement gap with deliberately nonconforming charter behavior. We have not established that a conforming charter will encounter it automatically.

---

## 🟣 4. B4 — Tillr beyond Git

This was a particularly successful part of the last day.

We built a real, offline, non-Git reference charter using paired evaluation: two independently supplied results are compared, and the workflow records a decision.

It exercises Tillr as a general workflow engine rather than as a Git automation system.

#### What we verified

| Scenario | Result |
|---|---|
| Both inputs present and valid | ✅ |
| Missing input | ✅ |
| Identical duplicate delivery | ✅ |
| Conflicting duplicate delivery | ✅ |
| Command malfunction and retry | ✅ |
| Interrupted publication | ✅ |
| Owner disappears before acknowledgment | ✅ |
| Recovery after restart | ✅ |
| Partial output followed by repair | ✅ |
| Equal totals but different underlying inputs | ✅ |
| Incorrect delivery identity | ✅ |

Five integrated test groups passed together in approximately **8 minutes 17 seconds**.

We also fixed a real Core/charter separation problem: non-landing workflows were encountering Git-specific release behavior that they should never have needed.

#### What this means for external charter authors

We now have much stronger evidence that Tillr can support workflows such as:

- Model evaluation.
- Media production.
- Data processing.
- Multi-stage analysis.
- Artifact generation and comparison.

But the guarantees remain precise. For example, one visible lifecycle transition does not necessarily mean a hook was invoked exactly once.

External systems must still support safe retry and recognize already-published results.

📄 [Paired charter conformance guide](../guide/paired-charter-conformance.md)

---

## 🧪 5. B5 and B6 — Moving beyond regression tests

This is our investment in finding defects **before a consumer discovers them**.

### B5 · Deterministic simulation and replay

We now have an approved architecture, a seven-task implementation plan, and the first two tasks integrated locally.

| Task | Progress |
|---|---|
| 1. Shared replay driver and Git receipt recovery | 🟢 Integrated locally |
| 2. Persistent evidence, comparison and bounded recovery checks | 🟢 Integrated locally |
| 3. Non-Git cancellation and restart | 🟡 Candidate prepared |
| 4. Delivery ordering, missed wakes and successor ownership | 🟠 Candidate under verification |
| 5. Destructive collection and dispatch races | ⚪ Pending |
| 6. Owner holds and auxiliary reviews | ⚪ Pending |
| 7. Schedule exploration and failure reduction | ⚪ Pending |

The replay system can already:

- Execute real production-backed recovery paths.
- Reproduce ordinary and resumed receipt sequences.
- Archive raw observations and normalized comparisons.
- Detect the first meaningful difference between executions.
- Distinguish an intentionally broken implementation from the repaired one.
- Preserve evidence when testing a changed implementation.

We deliberately avoided building a second, imaginary version of Tillr that merely simulates what we wish production did.

#### Why this matters

Today a failure might only occur when a specific sequence happens:

```text
Worker publishes result
         ↓
Coordinator disappears
         ↓
Another worker advances trunk
         ↓
Replacement coordinator starts
         ↓
Old result is delivered again
```

Instead of hoping ordinary integration tests encounter that sequence, we can increasingly arrange it deliberately and assert what must happen next.

That is a major improvement in our ability to reason about recovery.

📄 [Deterministic replay design](../design/drain-deterministic-simulation.md)
📄 [Implementation plan](../design/drain-deterministic-simulation-plan.md)

---

### 🧬 B6 · Fuzzing

We've started automated exploration of unusual inputs.

| Target | Executions | Result |
|---|---:|---|
| Landing review validation | 246,547 | 🟢 |
| Token and usage extraction | 89,255 | 🟢 |
| Planner retry movement | 68 | 🟡 Limited exploration |
| Workflow graph policy | 53,851 after repair | 🟢 Found and repaired fixture defect |
| Record-envelope decoding | 24,095 | 🟡 Candidate; throughput plateau |

The graph-policy experiment found a genuine problem in our test setup: missing workflow declarations meant we weren't testing the intended behavior.

We fixed it and ran a fresh campaign.

The record-decoder experiment also showed an unexplained plateau in execution count. That's not evidence of a confirmed hang, but it deserves investigation.

#### Still missing

The biggest remaining piece is **schedule fuzzing**: generating different legal orderings of worker completion, interruption, cleanup, delivery and restart, then reducing a failing sequence to the smallest reproducible example.

That depends on finishing more of B5.

---

## 📐 6. Statemap, Quint and Context DAG

These are related investments, but they have distinct objectives.

### 📐 Statemap — strong progress

```text
Structural liveness checks     🟩🟩🟩🟩🟩🟩🟩🟩🟩🟩
Generated enforcement         🟩🟩🟩🟩🟩🟩🟩🟩⬜⬜
Runtime migration             🟩🟩🟩🟩🟩🟩⬜⬜⬜⬜
Complete termination proof    🟨⬜⬜⬜⬜⬜⬜⬜⬜⬜
```

- All **24 original findings across 15 specifications** cleared.
- 151 isolated tests passed.
- Strict liveness validation is now a mandatory gate.
- Generated routers understand retry bounds and non-retryable errors.
- SQLite enforcement has been improved.
- Several production state machines have been corrected.

However, structural checks do not prove that arbitrary real-world executions terminate. External failures, lock ordering, scheduling fairness and incomplete runtime enforcement remain separate concerns.

### 🔭 Quint — promising, intentionally bounded

We used Quint to explore small models of recovery behavior.

The most useful results involved:

- Repeated landing attempts.
- Duplicate receipt recognition.
- Different ordering of recovery guards.
- A second worker advancing trunk between publication and retry.

We then compared selected model observations with real production-backed executions.

The models helped distinguish *why* a particular ordering was safe or unsafe. They have not yet established a universal correctness proof.

### 🧠 Context DAG — separate track

The precomputed-context and incremental-digest work remains valuable, particularly for cost and throughput.

The earlier implementation foundations are in place, and the more ambitious paired-cost evaluation is designed. We have not established measured savings from that proposed evaluation yet.

I would keep it separate from the immediate restart requirements.

---

## 🚨 7. The expanded consumer reliability campaign

We now have **three different bodies of evidence**, and we must not accidentally treat them as one completed checklist.

| Scope | Size | Purpose |
|---|---:|---|
| Historical incidents | 18 | Validate previous failure modes |
| Priority Flapboard reports | 20 | Reproduce serious consumer problems |
| Roadmap reliability audit | 53 entries | Find additional unaddressed risks |

There is some overlap, but much less than we initially expected.

The full roadmap audit grouped the 53 entries into:

- 🔴 **10 P0 risk groups**
- 🟠 **8 P1 risk groups**
- 🟡 **1 P2 diagnostic group**

These are groups of related risks, not counts of fixed bugs.

📄 [Reliability roadmap audit](../tasks/reliability-roadmap-audit.md)

### The ten P0 groups

| Group | Risk | Current position |
|---|---|---|
| **R1** | Evaluator input deleted before use | 🟠 Existing protection found; original cause unresolved |
| **R2** | Owner answer and conflict recovery deadlock | 🟠 Multiple paths identified |
| **R3** | Provider quota mistaken for malformed judge output | 🟡 Core repair tested; recovery/accounting open |
| **R4** | Landing receipt exists but settlement fails or falsely succeeds | 🟡 Strong verified candidate |
| **R5** | Incorrect dead-worker and lease cleanup | 🟠 More production-path verification needed |
| **R6** | Dispatch scope, capacity and spend violations | 🟡 Scope repair verified |
| **R7** | Invalid proof, stale selection and unsafe quarantine | 🟡 Several repairs underway |
| **R8** | Partial writer landing or lost promotion | 🟠 Significant open work |
| **R9** | Unbounded retries and ineffective escalation | 🟠 Some controls verified |
| **R10** | Runaway resource use and stalled supervision | 🔴 Immediate operational concern |

---

### 📦 The most important repairs in the shipping queue

This is where I think we need to improve our execution strategy.

| Repair | Evidence | Delivery |
|---|---|---|
| TILLR-129 · Custom Go check silently skipped | Reproduced; repaired; four-case matrix | 🟡 Committed locally |
| TILLR-72 · Whale escalation missed | Eight focused cases passed | 🟡 Candidate |
| TILLR-227 · Parallel reader missing ending capability | Reproduced and fixed | 🟡 Candidate |
| TILLR-61 · Quarantine disables entire suite | Reproduced; package tests passed | 🟡 Candidate; producer checks remain |
| TILLR-83 · Authorized split closure falsely reported invalid | Ten differential test groups passed | 🟡 Candidate |
| TILLR-235 · Quota continuation bypasses dispatch scope | Four current-source tests passed | 🟡 Candidate |
| TILLR-238 · Collector deletes verifier artifacts | Six focused groups passed; transient cleanup flag | 🟡 Candidate |
| TILLR-239 · Premature runner reaping | Production-shaped fixture prepared | 🟠 Not executed |
| R3 · Structured provider quota handling | Focused routing tests passed | 🟠 Outer recovery unresolved |
| R4 · Exact publication and receipt recovery | Focused tests and negative controls passed | 🟡 Candidate |
| Stored reader refusal and paused sibling | Scheduler path improved | 🟠 Two fixture failures being corrected |
| Trunk and GC wake generation handling | Strong positive and negative controls | 🟡 Candidate |
| Notification launcher duplication | Reproduced and focused repair passed | 🟠 Teardown evidence incomplete |

**There is a lot of valuable work here that consumers cannot benefit from yet.**

Your instruction to prioritize small, verified consumer-blocking fixes rather than waiting for an entire wave was the right correction.

We haven't delivered on that instruction quickly enough.

---

## 🔥 8. The resource incident

This was the most serious operational event of the day.

A large number of concurrent compiler processes accumulated inside the jail.

#### Observed by sysadmin

| Measurement | Observed |
|---|---:|
| Jail RAM | **40.18 GiB** |
| Jail swap | **2.55 GiB** |
| Compiler processes | **79** |
| Compiler anonymous memory | **33.62 GiB** |
| Go processes | **111** |
| Tillr processes | **86** |
| Remaining host memory available | **3.7 GiB** |
| Remaining host swap | **396 KiB** |
| Chromium children terminated by nohang | **12** |

You manually stopped the jail. We did not establish that the jail itself crashed or was killed by the kernel.

### The likely mechanism

The strongest evidence points to repeated cold compilation of detached notification-relay launches.

```text
Client wants notification relay
            │
            ▼
Launch Tillr from source
            │
            ▼
Cold compilation takes longer than expected
            │
            ▼
Client reconnects before relay is serving
            │
            ▼
Launch another Tillr
            │
            └─────────────── repeat 🔥
```

We found 72 matching compiler input configurations and a cluster of 80 build directories created in just over three minutes.

The evidence is strong, though we cannot reconstruct the exact command line of every historical compiler.

#### The repair

We've prepared a separate startup lock that protects the period **before** the relay acquires its normal serving lock.

The regression demonstrated duplicate launches before the repair and prevented them afterward.

Remaining work is to verify the complete lifecycle, including cleanup after failed launches and ownership transfer.

### Our current containment policy

We moved expensive execution into one shared, kernel-enforced resource group.

- **8 GiB RAM**
- **256 tasks**, including operating-system threads
- `GOMAXPROCS=2`
- Go build parallelism of one
- At least 24 GiB available host memory before admission
- Shared Go build cache
- Multiple agents can author and review simultaneously
- Only one expensive verification workload runs at once

We also corrected the earlier swap policy following your feedback. Swap is counted as memory usage, not treated as an independent reason to stop.

---

## ⚡ 9. The gate speedup — where we are right now

This has become the immediate bottleneck.

### The good news: parallelism really does help

We ran controlled benchmarks using the actual gate scheduler, 32 independent subprocess checks, six different execution orders, and deliberately failing checks to verify that performance improvements did not lose failures.

| Concurrent checks | Median runtime | Relative improvement |
|---|---:|---:|
| 2 | 692 ms | Baseline |
| 4 | 474 ms | 32% faster |
| 8 | 302 ms | 56% faster |

```text
2 checks  ███████████████████████  692 ms
4 checks  ████████████████         474 ms
8 checks  ██████████               302 ms
```

We subsequently strengthened the benchmark evidence parser, ran eight additional tests, and reproduced all 18 measurements exactly.

**These are synthetic scheduler results, not full-gate speedups.**

### The bad news: nested parallelism defeated the first repairs

The gate doesn't simply run independent programs.

Each of those programs can itself launch parallel work, which can launch further parallel work.

```text
Gate
 ├── Go affected tests
 │    ├── Package discovery
 │    ├── Parallel compilation
 │    └── Test processes
 │         └── More builds and subprocesses
 │
 ├── Repository gate tests
 │    ├── Multiple shards
 │    └── Tests that themselves launch Go
 │
 ├── Vet
 │    └── Module workers
 │
 └── Build
      └── Module workers
```

Limiting only the outer scheduler doesn't bound this whole tree.

#### Integrated gate attempts

| Attempt | Wall time | Task-limit events | Result |
|---|---:|---:|---|
| Original | 75s | 366 | 🔴 Could not judge |
| Outer concurrency cap | 434s | 1,347 | 🔴 Failed |
| Nested worker limits | 924s | 602 | 🔴 Failed |

These were **resource-faulted runs**, so comparing their wall times as though they were valid throughput measurements would be misleading.

The last integrated attempt recorded:

- 256 peak tasks.
- 602 task-limit events.
- No out-of-memory events.
- No memory-limit events.
- Approximately 1,703 CPU-seconds.
- Approximately 65 seconds of accumulated CPU pressure.

Of 78 failed individual tests in the affected-package check, **77 reported an explicit process-creation failure**. The remaining doctor test passed in isolation, but its original failure discarded stderr, so we cannot definitively attribute that one.

### The latest repairs

| Change | Status |
|---|---|
| Bound outer scheduler concurrency | 🟢 Committed |
| Detect unschedulable dependency cycles | 🟢 Committed |
| Bound affected-package discovery | 🟢 Committed |
| Bound affected-package compilation and invocation | 🟢 Committed |
| Bound change-build module workers | 🟢 Committed |
| Serialize heavy Go checks while retaining lighter overlap | 🟡 Applied; focused tests passed |
| Preserve inherited Go build flags | 🟡 Applied; all four declarations verified |
| Preserve inherited CPU limits for parallel packages | 🟡 Applied; regression passed |
| Bound cached and uncached shard workers | 🟡 Applied; full shard suite passed |
| Bound remaining build and vet worker pools | 🟠 Scratch candidate prepared |

#### Latest verification results

- ✅ Full affected-package suite — **285 seconds**, unchanged source fingerprint.
- ✅ Full shard suite — **124 top-level tests**, 60 seconds.
- ✅ Heavy-check scheduling regression.
- ✅ Dependency-cycle and cancellation controls.
- ✅ All four inherited build-flag regressions.
- ✅ Isolated doctor regression.
- ✅ Pack mirror verification.
- ❌ No successful integrated run of the latest combined changes yet.

#### The cost of our current approach

In an earlier batch of ten serialized verification jobs:

- Median queue wait: **232 seconds**.
- Longest queue wait: **460 seconds**.
- One 1.67-second check waited **268 seconds**.
- Total overlapping queue wait: **2,138 seconds**.
- Total actual execution time: **1,598 seconds**.

This explains why adding more authoring agents eventually stopped producing proportional progress.

**We have been producing candidate repairs faster than we can verify and ship them.**

---

## 🤖 10. DeepSeek, Sol and Astra

The provider experiment has been encouraging, but uneven.

### DeepSeek 1214

We identified the five provider-specific model rows and randomly selected from them for each direct DeepSeek launch.

The initial model-verification failures were caused by the difference between the configured provider-specific model name and the generic model identifier returned by the provider.

We confirmed the intended wire mapping and exact response aliases.

| Provider | Observed result |
|---|---|
| 🟢 Inferact vLLM | Completed useful implementation and review work |
| 🟢 Cohere FP8 | Completed implementation and reviews |
| 🟢 Morph FP8 | Completed substantive test and fixture preparation |
| 🟡 DeepInfra FP8 | Successful work, but also upstream overload errors |
| 🔴 Tenstorrent FP8 | Repeated upstream 429 errors; no confirmed successful completion here |

#### What I think we've learned

DeepSeek is useful for a surprisingly large portion of this work:

- Source tracing.
- Preparing regression fixtures.
- Constructing isolated patches.
- Checking candidate equivalence.
- Reviewing specific execution paths.
- Producing test coverage and evidence inventories.

However, we still saw agents propose changes that conflicted with project constraints or had incomplete test assumptions.

Examples included:

- Recommending a Go cache override despite the shared-cache rule.
- Preparing a test of a state that production cannot normally commit.
- Introducing timing-dependent concurrency tests.
- Assuming a recovery candidate retained fields that the public API copies rather than mutates.

Those are precisely the places where stronger independent review earned its cost.

#### My recommended allocation

| Work | Preferred model |
|---|---|
| Mechanical investigation and source inventory | DeepSeek |
| Narrow implementation and test preparation | DeepSeek |
| Routine evidence review | DeepSeek |
| Difficult integration and ambiguous failures | Sol |
| Cross-system correctness, concurrency and final safety review | Astra |

I would continue using DeepSeek heavily, but **we still need measured completion rates, actual cost and time-to-usable-result** before claiming that a particular provider is the best choice.

The requested per-seat rotation and performance comparison feature is recorded as high priority. It is not yet implemented.

---

## 📣 11. Consumer coordination

An earlier Flapboard snapshot showed:

| | Count |
|---|---:|
| Total reports | 234 |
| Active | 151 |
| Urgent | 1 |
| High priority | 60 |
| Normal priority | 74 |
| Low priority | 16 |

We've also been actively helping consumers distinguish Tillr failures from workflow-design problems.

#### Particularly important recent threads

**TILLR-235 — review, retry and wrong-checkout behavior**

This has exposed several separate problems rather than one simple loop:

- Historical objections being mixed with fresh feedback.
- Reviewers seeing a different checkout from the advertised candidate.
- Retry guidance referring to the wrong design run.
- Accepted review evidence followed by a refusal about a different head.
- Dispatch-scope enforcement during quota recovery.

The scope repair is now verified against current sources. The other issues remain separate.

**TILLR-236 — candidate custody and malformed verdicts**

The consumer successfully completed a manually verified landing and hosted CI. That resolved their immediate delivery problem, but it did not establish that Tillr's automatic recovery was correct.

**TILLR-238 — verifier directory collected prematurely**

We reproduced the original failure and now have a candidate that protects both the verifier's writes and the consumer reading its result.

All six focused groups passed. The execution wrapper observed a transient populated resource group that cleared approximately two milliseconds later. We retained that qualification rather than silently declaring a completely clean run.

**TILLR-239 — premature runner reaping**

Our original test fixture represented an unrealistic ownership state. We replaced it with a more faithful fixture using real claim, staging and collection paths. Static review is encouraging; runtime verification remains outstanding.

**DOTFILES-20 — compaction stalls**

We identified two long failed compactions, approximately **10m54s** and **9m14s**, and passed along the retained aggregate evidence.

The historical cause remains unproven. The diagnostic improvements being developed elsewhere should not be described as a confirmed timing fix.

---

## 🧭 12. Where I think we've gone wrong

I want to be candid about this part.

### 🔴 We've allowed the verification queue to become the campaign

The resource problem is real and deserves repair. But the campaign has increasingly become a project to repair its own testing infrastructure.

There is a risk we spend another day building excellent verification mechanisms while consumers continue experiencing defects for which we already have credible fixes.

### 🟠 We have too much work in progress

At the pause:

- 21 local commits ahead of origin.
- 18 modified tracked files.
- Three new untracked files.
- Multiple independently prepared candidate patches.
- Several new regression overlays.
- More repairs waiting for integration than we can verify concurrently.

The breadth is impressive. The delivery state is not ideal.

### 🟠 We've expanded scope faster than we've retired scope

The original 18 incidents were joined by 20 priority reports, a complete roadmap audit, deterministic replay, fuzzing, formal modeling, gate optimization, provider evaluation, resource incidents and unrelated CI cleanup.

All have merit. They should not all have equal scheduling priority.

### 🟡 We've sometimes overinvested in fixture engineering

A few regressions needed multiple generations because the test itself did not reproduce production accurately.

Correcting those tests is essential. But we should prefer smaller production-backed tests and fewer elaborate scratch harnesses when possible.

### 🟢 What has gone right

We have consistently:

- Preserved failed evidence.
- Avoided treating skips and timeouts as passes.
- Distinguished candidate repairs from shipped repairs.
- Found defects that simple happy-path testing would have missed.
- Kept the automated drain stopped.
- Avoided raising resource limits to hide uncontrolled concurrency.
- Established much stronger evidence about where Tillr's guarantees begin and end.

I would retain those disciplines.

---

## 🚀 13. My recommended plan from here

I would **change the campaign's delivery order**, not abandon its reliability goals.

### Phase 1 — 🟢 Finish the verification bottleneck

**Objective: one trustworthy, repeatable path to shipping changes.**

1. Finish the remaining build and vet worker limits.
2. Resolve the known test barriers that assume multiple workers.
3. Integrate the already-tested scheduling and shard changes.
4. Run the integrated gate under the existing resource ceiling.
5. Measure actual throughput, resource usage and cleanup.
6. Resolve any genuine remaining failures.
7. Push the verified combined revision.
8. Monitor hosted CI for that exact revision.

**Exit condition:** a successful integrated gate, no resource-limit events, no missing required checks, and a clean checkout.

I would not begin another round of speculative performance optimization before achieving this.

---

### Phase 2 — 🚑 Deliver the critical consumer repairs

**Objective: convert existing evidence into delivered value.**

My proposed shipping order:

| Order | Repair | Why |
|---:|---|---|
| 1 | Dispatch-scope enforcement | Prevent unauthorized continuation |
| 2 | Exact final landing receipts | Prevent false completion |
| 3 | Verifier directory ownership | Prevent destruction of active work |
| 4 | Split-closing recognition | Prevent legitimate work being faulted |
| 5 | Provider quota classification | Prevent unnecessary retries and incorrect faults |
| 6 | Notification startup serialization | Prevent another runaway build incident |
| 7 | Stored reader refusal custody | Preserve review evidence and avoid stuck groups |
| 8 | Watch escalation and staging capabilities | Restore operator and workflow visibility |

Each should be a small coherent delivery where possible:

```text
Confirmed failure
       ↓
Permanent regression
       ↓
Minimal repair
       ↓
Negative controls
       ↓
Applicable verification
       ↓
Commit → Push → CI → Consumer notification
```

We should not wait for all eight before shipping the first.

---

### Phase 3 — 🛡️ Establish the remaining restart blockers

**Objective: determine exactly what prevents safe attended operation.**

Work through the remaining P0 groups and classify each as:

- ✅ Repaired and verified.
- ✅ Demonstrably excluded from the proposed operating scope.
- 🟡 Detected with a documented, safe recovery procedure.
- 🔴 Unresolved and capable of causing serious harm.

The third category needs explicit judgment. A documented workaround is not automatically sufficient for high-risk failures.

I would focus heavily on:

- Wrong-checkout review and settlement.
- Lost or stale approval evidence.
- Partial writer delivery.
- Unbounded retries and spending.
- Active ownership during cleanup.
- Operator holds and dispatch scope.

---

### Phase 4 — 🧪 Complete the reusable reliability machinery

Finish:

- B5 deterministic replay Tasks 3–7.
- B6 schedule fuzzing and failure reduction.
- Remaining charter conformance evidence.
- The expanded C1 audit.
- Statemap runtime obligations that directly affect restart safety.

Keep broader Context DAG, provider-reporting and performance work on their own tracks.

---

### Phase 5 — 🐋 Controlled attended restart

Only after the agreed restart requirements are satisfied and you explicitly authorize it.

My proposed starting configuration remains:

| Setting | Proposal |
|---|---|
| Ordinary agents | **2** |
| Express agents | **1** |
| Seat profile | **deepseek-codex** |
| Supervision | Attended |
| Scale-up | Evidence-driven |
| Automatic expansion | Disabled initially |

The existing operating ruling specifies 3+2, so the proposed 2+1 reduction still needs your approval.

Before restarting, we would verify:

- Installed binaries correspond to the intended revision.
- Existing candidates, holds, pins and pending work are preserved.
- No unexpected live ownership remains.
- The gate is healthy.
- Monitoring and escalation are active.
- We have explicit stop and recovery criteria.

Then we observe actual operation before increasing concurrency.

---

## 💡 14. The decisions I think are worth discussing

There are four strategic questions I would like us to settle before resuming.

#### ① How much more verification infrastructure do we want before shipping?

My recommendation: finish the immediate bounded-concurrency repair, establish a trustworthy gate, and stop expanding that initiative until we've shipped the existing critical fixes.

#### ② Should the restart requirements remain as broad as they are?

Our current plan requires substantial B5, B6 and C1 completion before C2.

We could retain that requirement, or consider a narrower **attended-operation eligibility standard** while keeping the full requirements for unattended operation.

That would be a substantive policy change, not something I would do unilaterally.

#### ③ How much parallel authoring do we actually want?

We have demonstrated that ten authoring agents can generate more work than one verification slot can absorb.

I would consider limiting simultaneous implementation work to three or four independent repairs, with additional agents used for targeted review and research only when they help those repairs ship.

#### ④ What is our primary success metric?

I would shift toward:

> **Verified consumer-blocking defects shipped per day, with no resource incidents or false approvals.**

Rather than commits, workers running, tests written, or investigations completed.

---

## 🏁 Bottom line

| Question | My assessment |
|---|---|
| Is Tillr substantially better than 24 hours ago? | 🟢 **Yes** |
| Have we found meaningful previously unknown defects? | 🟢 **Yes** |
| Is the non-Git charter direction viable? | 🟢 **Yes, with documented boundaries** |
| Is deterministic replay proving useful? | 🟢 **Yes** |
| Is DeepSeek a viable direct-agent option? | 🟢 **Yes, with provider reliability caveats** |
| Is the verification system sufficiently reliable? | 🟠 **Not yet** |
| Are we shipping fixes quickly enough? | 🔴 **No** |
| Is the automated drain ready to restart? | 🔴 **Not under our current criteria** |
| Would I continue the campaign? | 🟢 **Yes, with tighter delivery discipline** |

**My strongest recommendation is that we stop widening the investigation for a while and concentrate on converting what we've already learned into a reliable, shipped system.**

We have enough evidence, enough identified defects, and enough promising repairs to justify a delivery-focused stretch of work.

---

⏸️ **Everything remains paused.** No agents, queued builds, commits, pushes, deployments, or drain restarts are being initiated.
