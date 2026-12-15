---
title: "Reliability campaign: roadmap repair order"
status: accepted
stage: DECIDED
next: "Challenge the five critical consumer reports and the five cross-cutting risks before restart."
tags: [tillr, reliability, testing]
---

# Reliability campaign: roadmap repair order

On 2026-12-15 we reviewed the full [roadmap](../tillr/roadmap.md) at `d4fa3d3cc`, including
its older numbered backlog, promoted entries and Icebox. The [campaign](./reliability-campaign.md)
still counts **18 historical incidents** and **20 priority reports** separately. The keys below
name groups of tests, not additional incidents. A report describes what to challenge, not a
verified diagnosis. A shipped repair gets a regression check, not a second implementation.

**Dispatch order:** start with P0 (restart risks), then P1 (incorrect results or recovery with
bounded impact), then P2 (misleading or slow feedback with a working alternative). Run independent
cases together. Within a priority, take a reproduced failure before an untested hypothesis.
Promote any case immediately on work loss, unauthorized execution, false success, a crash loop,
unbounded spend or no safe next action. A real risk outranks its source row's general priority.

**Ship critical fixes as they are ready.** Give a reproduced P0 that blocks a consumer the
next available repair and verification slot. Keep its failing regression, verify the fix and
negative controls, and run the applicable gate. Push the smallest safe change and tell the
consumer which revision to verify. Do not wait for unrelated cases or the full C1 audit.
Keep broader replay, recovery checks and consumer confirmation open separately. A partial
fix that can lose work or report false success is not ready to ship.

For each distinct trigger use the [campaign evidence rules](./reliability-campaign.md#priority-extension-20-reports-awaiting-verification).
Record the revision, owning layer, setup, ordered actions, expected and observed effects, negative
control, permanent regression and disposition separately. Keep an unanswered case open even when
another case in its row passes. In C1, link duplicate reports to the same trace only when the
trigger, state transition and result agree. **C2 requires a disposition for every P0 trigger**:
repair and verify it, demonstrate exclusion in the proposed operating scope, or keep restart blocked.
List residual P1 and P2 risks with their recovery path. No missing observation counts as a pass.

## P0: Five critical consumer reports

These are the five Critical rows in the [Wave 2 index](../tillr/roadmap.md#wave-2-consumer-reliability--bug-index).
R2 includes the malformed-amendment case from the first twenty. The other four need separate
proof. Exercise both orders of competing operations with B5, vary inputs and schedules with B6,
and use real disposable files, Git and SQLite where replay cannot establish the effect.

| Case and owner | Reproduce | Required result and control |
| --- | --- | --- |
| R1 · Core B2 · evaluator loses producer session | Collect before and after a reused producer's last consumer settles. Separately remove `session-id` before evaluation. | Retain live inputs. A missing file must not crash the loop or silently start unrelated work. Verify normal reuse and later cleanup. Missing-file handling alone does not prove the collector deleted it. |
| R2 · Core B1 · unread answer versus retry | Raise a conflict with `node-answer-unread`. Separately test automatic dispatch and retry for a blocked item with a raised `conflict-design` and compare a genuine owner hold. Try a valid recorded answer before and after restart, then the malformed amendment from `TILLR-22-conflict-answer-malformed-amendment-deadlock`. | Consume valid input once on the next eligible pass. For invalid input name a correction the retry path actually accepts. Never bypass a real owner hold. |
| R3 · Adapter and Core B1/B3 · review quota | Script five-hour and seven-day Claude/Opus quota refusals after a passing gate, then an unreadable response without quota evidence. | Preserve the candidate, show the review-seat alarm, release capacity and resume when eligible without charging a worker retry. A malformed verdict must not masquerade as quota or approval. |
| R4 · Git landing and Core B3 · busy store after publication | Force `SQLITE_BUSY` and exit 4 before and after a durable final landing receipt. Repeat with an intermediate answer, wrong candidate and no receipt. | Only matching final proof closes the item. Recover once, without another landing, duplicate spend or `land-harness-error`. Preserve a later promotion and a newer trunk tip. |
| R5 · Core B1/B2 · stale lease blocks healthy work | Compare a dead worker, a live matching holder, a reused process ID and a lane reassigned to another item. Restart before state projection. | Reconcile proven dead ownership without a false `invalid cross-table state tuple`. Protect live or uncertain work. Prove a ready peer progresses. A real cross-item collision must still be detected. |

## P0: Risks outside the critical rows

| Case and owner | Required replay and distinguishing control |
| --- | --- |
| R6 · Core B1 · [quota and scope](../tillr/roadmap.md#urgent-drain-quota-burn-and-scope-controls) | Narrow intake across restart, including same-run backend moves, conflicts, heavy repair, alert requests and descendants. Account for blocked attempts and ordinary/express limits. No excluded launch or spend. Allow an admitted peer, then resume the original run after explicit unpause. Check the mid-run token ceiling separately from retry counts. |
| R7 · Git B3 · [wrong proof](../tillr/roadmap.md#3-a-gate-that-names-what-failed) | Plant a failing second test. Vary custom versus built-in selectors, whole-module quarantine, partial triage, legacy markers, stale declarations, changes to the base, missing checkout and cache inputs. Require the actual check and matching base/tree proof, not a log string. Keep unrelated skips and named-test isolation. A changed tree cannot inherit an unrelated verdict. |
| R8 · Git and Core B1/B3 · [partial landing](../design/parallel-writer-settlement-ordering.md) | Reverse writer completion, interrupt before each commit is pinned, and remove one sibling ref before joining. No early release, partial join, duplicate advancement or success without retained evidence. Race post-land sync against promotion: mirrored design work must remain `in-queue` at `seat=plan`. Separately require a Principle-Zero design item with `no-change.json` to advance to `seat=build`. Test parallel readers independently in H3. |
| R9 · Core B1 · [unbounded retry](../tillr/roadmap.md#wave-2-consumer-reliability--bug-index) | Distinguish orphan restarts, unread serial reviews, malformed answers, unchanged build/design cycles, the `conflict-answer@v1` checker using a stale tree or ref for `plan-task-invalid`, and post-gate objections. Compare the staged candidate with the actual checker checkout and verify diff direction. Repeat exact and reworded evidence, then change one prerequisite. Bound unchanged attempts, preserve real progress and identify the next authorized actor. A predicate test alone cannot prove termination. |
| R10 · Core B2 and Git proof · [runaway resources](../tillr/roadmap.md#4-a-drain-that-runs-unattended) | Delay relay startup across reconnects, cancel a scratch sweep, advance a red trunk during heavy proof, and feed a quarantine commit back into proof selection. Require bounded launches, no self-triggering commit chain, eventual exit or explicit hold, and a successful later launch. Measure actual processes and pressure, not just configured limits. |

R5 also covers two live paths sharing one warm slot, premature eviction, lost preserved changes,
wrong-process cleanup and failed recovery after a history rewrite. Test dirty, pinned, active,
read-only and genuinely idle controls. For split closure and post-gate review, compare an authorized
live descendant against an unrelated blocked attempt. Neither a missing aggregate process nor a
name suffix proves that a lease is free. Verify quarantine clears after the last legitimate member
settles. Do not confuse this with the dead-worker case.

## P1: Recovery, evidence and visibility

Each semicolon separates checks that can fail independently. Use the same red-before-repair and
control requirements as P0. These groups include defects listed as features or normal priority.

| Case and owner | Compare and verify |
| --- | --- |
| H1 · Core B1 · usable recovery | Restart unjudged work and judge starvation under full build capacity; close split parents with mismatched claim classes; distinguish failed infrastructure from exhausted worker attempts. Vary parent versus child retry identity, actual owner decisions, repeated versus changed findings and cleared versus unchanged faults. A proposed fix command must work atomically on its advertised state. |
| H2 · Core and Git B1 · intake and scope | Use custom roadmaps for promotion, graduation and boundary checks; race idea appends, sync and duplicate intake; vary lineage and transitive unpause, unanswered dependencies, late comments and completed child work. Verify exact authorized paths, no stale holds and no lost item. Test sibling objector versus actual answer base and changed trunk on return. |
| H3 · Composition B3/B4 · review and delivery | Vary coverage findings with no task, criterion categories, extra evidence, exit-zero verdicts without summary markers and objection endings. Check brief/schema agreement, current versus historical findings, split rationale, passed checks and prior answer/refusal handoff. Keep parent proof separate from review authority after lane disposal. Exercise missing evaluator brief kind, reader capability, refusal order and spent-but-failed siblings. Only validated successes survive retry. |
| H4 · Core B2/B3 · runtime contracts | Distinguish missing install root from invalid workflow, validate adapters and relative paths after a directory change, and locate outputs with a custom lane root. Compare resumed multiline reports, empty final turns, obstacle-hook failures, shell tracing storms, silent versus active workers and stale keeper identities. Require bounded recovery, not a false successful run. |
| H5 · Git B3 · repair and gate reliability | Advance trunk during attribution and reversion; deduplicate fixers, release acquitted candidates and retire test repairs only against matching evidence. Replay change checks and failed metadata amends under normal hooks. Check fresh clone, missing green ref, sandbox input declarations, cross-mount roll, cache contamination, shard timeouts and parallel fixture failures against isolated controls. |
| H6 · Core B2 · storage and scheduling | Hold then release a database reader; distinguish checkpoint progress from command latency. Measure history growth, idle reads, lock contention and disk accounting. Compare low CPU with real contention before reducing capacity. Preserve evidence across cleanup, interrupted writes, empty status files and detached proof recovery. |
| H7 · Core B1 · misrouted work | Distinguish inspection commands from real tooling defects, non-build obstacles from design requests and mechanical work from design decisions. Resolve the named cause and verify the item moves without spurious defects, retries or hidden holds. |
| H8 · Core B3 · missed or wrong operational action | Deliver operator notices to the intended session; vary cursor, reminder, settlement and reopen. Test invalid remedy commands, stuck triage, missing verdict events, rejected pushes, stale keeper and loop status, wrong store or log path, dropped backends, side-duty failures and hosted results for the wrong revision. Prove a genuine new alert still reaches its owner. |

For [external charters](./reliability-campaign.md#b4-reusable-conformance-kit-and-non-git-reference-charter),
apply H3 separately to hook completion with missing or stale criterion judgments, read-only
`complete: false`, skipped command links, non-Git replacement, rejected graph changes and missing
briefs. Replay partial publication, changed evidence and recovery without Git. Unauthorized moves
or false completion are P0. Do not impose Git landing rules on Core.

## P2: Diagnostics and boundaries

**N1 · Core B3.** Compare elapsed time with CPU for slow-gate warnings, unknown cost with missing
usage, and normal review or child completion with repeated conflict or wasted-work alarms. Test
`heavy-fault` at both proof phases and `rolling-unknown` after replacement. Check stale sequence
wakes, display latency and interactive input stalls with real terminal and pipe controls. Escalate
to H8 if the operator loses an actionable signal. Do not settle a still-current failure to silence it.

**Scope check.** The Wave 2 case column covers every row, including mixed requests. Wave 3's
existing dispatch, cleanup, proof and status problems go to R5–R7 and H8. Wave 5's non-landing,
publication, alarm and test failures go to H3, H5, H6 and N1. The older numbered sections supply
controls for those same cases. Keep already shipped safeguards, including protected shared paths
in the [Icebox](../tillr/roadmap.md#icebox), as regression controls. A new unauthorized write is P0.

New commands, faster defaults, capacity tuning, cross-repository features, packaging redesign,
new policy choices, scheduled audits, model selection and the rest of the Icebox retain their own
order. So do the state-machine migration, context evaluation and broader formal proofs. A feature
request is not evidence of a defect. This audit authorizes neither a policy change nor a restart.
