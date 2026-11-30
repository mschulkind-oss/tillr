---
title: "An item can land owing a live-environment proof, stay visible until proved, and take its own failure back — plan seed"
status: draft
stage: SKETCH
stage-since: 2026-11-30
tags:
  - tillr
  - item
  - drain
  - gate
  - view
  - live-proof
  - plan
summary: "Implementation-plan seed for tillr-owed-live-proof.md, held at SKETCH until OQ-LP1, OQ-LP2, and OQ-LP3 are ruled and the design is placed on the roadmap."
next: "Complete task breakdown and promote to DECIDED once OQ-LP1, OQ-LP2, and OQ-LP3 in tillr-owed-live-proof.md are ruled."
depends-on:
  - tillr-owed-live-proof.md
  - tillr-owed-live-proof.md#OQ-LP1
  - tillr-owed-live-proof.md#OQ-LP2
  - tillr-owed-live-proof.md#OQ-LP3
vantage:
  status-chip: true
---

# An item can land owing a live-environment proof, stay visible until proved, and take its own failure back — plan seed

**Status:** 2026-11-30. Seed (`stage: SKETCH`) for [`tillr-owed-live-proof.md`](./tillr-owed-live-proof.md). Held under *Blocked* until [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1), [`OQ-LP2`](./tillr-owed-live-proof.md#OQ-LP2), and [`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3) are answered and the design is placed on [`roadmap.md`](../tillr/roadmap.md).

> **In short.** Four vertical slices turn [`tillr-owed-live-proof.md`](./tillr-owed-live-proof.md) into tested code without guessing task-level details ahead of [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1)–[`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3).

**Why it matters.** Keeping the plan as a seed until [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1)–[`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3) settle avoids rewriting slice checklists after the owner rules on mechanical verdict authority, dependent holding vs. flagging, and tip-revert vs. forward-only repair.

**The shape.** Four slices matching [Section 7.4 of the design](./tillr-owed-live-proof.md#74-sequencing): `tillr-gate` `--live` tier and `tillr-item` `live-run` criteria (`s1`), `tillr-view` owed-proof and dependent-flag surfaces (`s2`), `tillr-drain/internal/liverun` single-environment lease and tip bisection (`s3`), and closed-loop failure reopen with `<run-scratch>/live.logs/` staging (`s4`).

**Cost.** Zero build work runs from this seed until [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1)–[`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3) settle and `stage` advances to `DECIDED`.

**Start at [Section 1](#1-planned-slices)** — the four build slices and their ruling dependencies.

**Needs your ruling:** [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1), [`OQ-LP2`](./tillr-owed-live-proof.md#OQ-LP2), [`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3) in [`tillr-owed-live-proof.md`](./tillr-owed-live-proof.md).

**Reads with:** [`tillr-owed-live-proof.md`](./tillr-owed-live-proof.md) (parent design, decisions [`D-LP1`](./tillr-owed-live-proof.md#D-LP1)–[`D-LP7`](./tillr-owed-live-proof.md#D-LP7)).

---

## 1. Planned slices

Task checklists, file diffs, and verification commands will be expanded here when [`tillr-owed-live-proof.md`](./tillr-owed-live-proof.md) settles [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1)–[`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3):

1. **Slice 1 — `tillr-gate` `tier: "live"` runner and `tillr-item` `live-run` claim class** ([design Section 3.1](./tillr-owed-live-proof.md#31-criterion-schema-monotonic-hardening-and-the-landing-barrier), [Section 3.2](./tillr-owed-live-proof.md#32-who-may-record-the-proof), [Section 4.1](./tillr-owed-live-proof.md#41-why-a-declared-tier-live-check-class-beats-a-lane-seat); verdict actor gate depends on [`OQ-LP1`](./tillr-owed-live-proof.md#OQ-LP1)).
2. **Slice 2 — Queue-view owed-proof surfaces and dependent flagging** ([design Section 3.3](./tillr-owed-live-proof.md#33-where-the-queue-view-shows-what-is-owed), [Section 6.2](./tillr-owed-live-proof.md#62-named-verification-test); ships `TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded` in `tools/tillr-view/owed_proof_test.go`).
3. **Slice 3 — `tillr-drain/internal/liverun` per-environment lease, tip coalescing, and failure bisection** ([design Section 3.4](./tillr-owed-live-proof.md#34-holding-versus-flagging-dependent-items-while-the-proof-is-owed), [Section 4.2](./tillr-owed-live-proof.md#42-keeping-the-live-step-from-running-in-every-lane-at-once), [Section 4.3](./tillr-owed-live-proof.md#43-environment-unavailability-versus-a-failed-proof); default edge hold vs. flag depends on [`OQ-LP2`](./tillr-owed-live-proof.md#OQ-LP2)).
4. **Slice 4 — Closed-loop failure reopen, `<run-scratch>/live.logs/` repair brief, and `live-env-unavailable` watch rule** ([design Section 5.1](./tillr-owed-live-proof.md#51-effect-on-the-item-that-already-landed), [Section 5.2](./tillr-owed-live-proof.md#52-effect-on-items-that-depend-on-the-failed-item); clean-tip revert vs. forward-only repair depends on [`OQ-LP3`](./tillr-owed-live-proof.md#OQ-LP3); ships `TestFailedLiveRunReopensLandedItemAndReconcilesDependents` in `tools/tillr-drain/drain/live_proof_test.go`).
