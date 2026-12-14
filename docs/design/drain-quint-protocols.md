---
title: "Check concurrent landing and recovery with Quint"
status: draft
stage: DESIGN
next: "Map one restart trace to model actions and define how to compare the model with Go."
tags: [tillr, correctness]
---

# Check concurrent landing and recovery with Quint

**Status:** Design brief, 2026-12-14. Not a build plan.

Quint describes how several participants can act in different orders. Start with two workers offering changes while the drain restarts between landing and settlement. A valid sequence for one worker can still lose the other worker’s change.

## First case

Model the base, offered trees, trunk, leases and settlement records. Check that no change lands twice, no acknowledged landing disappears, and every eligible item can progress once faults stop and each participant gets a turn. State the exploration bounds. Show a counterexample with a deliberately omitted guard.

## Evidence and follow-up

Map a counterexample to a replayable [simulation](./drain-deterministic-simulation.md). Compare the same actions with recorded store events. Report missing observations as unknown, not a pass. Expand to lease acquisition, concurrent replay and recovery only after the first comparison works.

**Reads with:** [Landing principles](./landing-principles.md) and [state-machine checks](./statemap-liveness.md).
