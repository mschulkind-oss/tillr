---
title: "Build and test closed-loop recovery before opening the pilot queue"
status: draft
stage: DESIGN
updated: 2026-12-30
planning-actions: none
depends-on:
  - closed-loop-drain-and-seat-contracts.md
summary: "Seed for the composition checker, drain recovery, seat contracts, and isolated replay milestone."
---

# Build and test closed-loop recovery before opening the pilot queue

**Status:** 2026-12-30. The [design](closed-loop-drain-and-seat-contracts.md) is accepted with no open questions; this seed is ready for a planner to expand against the current source tree. The design governs behavior; the tree governs current paths, APIs and reusable machinery.

## Start with a clean baseline and a closed pilot boundary

Recheck the source statemap set and the distribution mirrors separately. Run source checker tests and repository verification, including export drift and production consumer bindings, plus the pack sync check. The prior preflight found duplicate mirrored declarations and candidate-landing export drift. Establish a green baseline before C1; do not delete a mirror or disable drift verification to get there. Record the commands and results the planner actually observes.

Prepare the isolated milestone before dispatching its first item. Inventory explicit admissions and show that unrelated ordinary, express and generated intake stays parked while attached qualifying repairs can enter. Test activation and rollback with a disposable store, including restart and in-flight work. At rollout, enable the verified pilot admission list and start live dispatch immediately. Keep existing roadmap items and ranks intact.

## Keep the nine composition slices and serialize the shared writes

The paths and symbols below are source seams to validate, not a per-file edit contract.

| Slice | Requires | Build seam and acceptance witness |
| :--- | :--- | :--- |
| C1: canonical loader and composed proof | Green baseline | Start in [`tools/statemap`](../../tools/statemap/) with spec parsing, repository discovery, automatic checking and CLI. Reject duplicate canonical names, missing child outcomes, manual-only fallback and a successful admission paired with an indefinitely refusing branch. Preserve legacy local exports and keep pack checks separate. |
| C2: production bindings | C1 | Extend verifier reachability for strict progress, durable admission and observation, and owner publication, queue read and immediate delivery. Remove a production consumer while keeping test fixtures intact and require a red gate. |
| C3: one durable settlement pilot | C2 | Reuse [`drain`](../../tools/tillr-drain/drain/) transaction, pass reconciliation and `owner_question.go` seams with [`tillr-view`](../../tools/tillr-view/) and [`tillr-watch`](../../tools/tillr-watch/). Prove failed admission, faulted-but-queued or closed child, deadline, restart, stale receipt, failed question publication and failed delivery. Replay blocking delivery and nonblocking batching. |
| C4: remaining hold and command recovery | C3 | Use hold lifecycle, workflow settlement, planner, split and restage seams. Replay Case 2 through the actual offered landing path: dirty base, source-and-mirror criterion, partial repair, typed check refusal and parent continuation. Verify real scope escapes still require evidence. |
| C5: run recovery, cutoff and health | C3 | Use run recovery, `AuthorizeRetry`, backend health ingress and [`cutoffadmission`](../../tools/tillr/cutoffadmission/). Replay missing authorization under Milestone 2 with both qualifying generated repair and durable policy refusal; forbid generic fixer filing. Replay four provider timeouts with unchanged item budget and no dependent dispatch on the unhealthy backend. |
| C6: heavy proof | C3 | Reuse [`heavy`](../../tools/tillr/heavy/) and the drain's heavy link and loop seams. Prove per-check receipts, stale tip supersession, lock release, and no false green when one repair fails. |
| C7: enforcement | C4–C6 | Enroll the three targeted routers once green, then ratchet remaining routers and reject new unenrolled routers. Keep structure and generated drift fast, and production binding checks in the heavy gate. |
| C8: offline atlas | C1 | Use statemap export and the shared loader. Prove deterministic/check-only export, safe handling of input as data and rejected malformed overlays. Exercise every machine diagram and the composition diagram offline: open fullscreen, wheel zoom, drag pan, follow state paths and select traces. |
| C9: Tillr snapshot | C8 | Use the read-only view/store boundary. Prove consistent counts, bounded mapped traces, digest match, sensitive-data exclusion, and no writes, including an empty-store control. |

C4–C6 can prepare independently after C3. Serialize shared fault writer, pass-hook and [repository statemap config](../../.statemap.json) integration. Revalidate generators after rebasing. Reuse live exits already built through the [automatic-recovery plan](statemap-liveness-plan.md); do not dispatch two items for the same router edge. Keep C8 out of runtime packages.

## Prove the seat and dispatch changes before measuring them

| Slice | Requires | Build seam and acceptance witness |
| :--- | :--- | :--- |
| S1: effective brief, validated handoff and usage | C3 outcome contract | Map request/amendment rendering, workflow outputs, native runner and store usage writers. Use Case 1 replay inputs for request-item `LEFT-UNDONE`, designer answer, resume crash and stale retry authorization. Prove preservation, no duplicate consumption and actual usage or explicit unknown. Integrate stale authorization with C5. |
| S2: contracts and child context | S1 and C3 | Map seat policy and task authoring, workflow child admission, and context artifact resolution. Exercise both spike modes, source provenance, reuse by slices, and matching designer wake on success and failure. |
| S3: rung ledger and cord | S2, C4–C6 | Reuse the recorded attempt and dispatch-policy boundaries. Test all three buckets, rank pressure, configurable consultation policy, and release. Count only admitted pilot items toward the Bucket C broken-item cap and update admitted state cleanly on fault while keeping parked backlog faults visible separately. |
| E1: paired benchmark, cold test, and escalation calibration | Versioned S2 contracts; treatment needs S3 | Freeze cases and evaluation before running. Test arm isolation and complete result collection, including timeouts, unknown usage, independent review, post-experiment surveys, and human-in-the-loop escalation calibration (recording owner reviewer judgments on whether each surfaced question/escalation should have been asked). Treat designer tool limits as a benchmark variable, not a production permission change. |
| E2: Case 1 checkpoint replays | E1, S1–S3, C5 | Clone the `tricky`, forced split and spike checkpoints into disposable stores and worktrees. Preserve base, candidate and effective spec; compare measured outcomes, and keep deterministic fault reproductions separate from live-model comparisons. |

Within the isolated milestone, admit baseline and boundary work first, then the composed recovery substrate, seat and rung work, and finally the benchmark and replay items. The offline atlas can proceed after C1 and need not wait for runtime integration. Release the milestone only with verified routing and the per-case evidence packet, not just a summary. Do not admit the old backlog as part of that release.
