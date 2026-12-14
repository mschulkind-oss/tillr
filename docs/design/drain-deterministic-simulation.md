---
title: "Replay drain failures with deterministic simulation"
status: draft
stage: DESIGN
next: "Choose the smallest repeatable fault schedule and map it to existing Go test seams."
tags: [tillr, correctness]
---

# Replay drain failures with deterministic simulation

**Status:** Design brief, 2026-12-14. Not a build plan.

A worker commits, the drain stops before settlement, and a new loop starts. Can it account for the commit exactly once and either finish the item or name who can move it? A simulation should reproduce that sequence without paying for an agent.

## First case

Start with one restart during settlement. Run real drain and landing logic with a temporary store and repository, scripted workers, and a controlled clock. Record the seed (the number that determines the schedule), ordered events and failing assertion. Replay must reproduce the same outcome. Include a deliberately broken transition to show the test detects it.

## Evidence and follow-up

After recovery, check the landed tree and count, ownership of leases, and the next action for every unfinished item. Bound the number of steps after faults stop. A legitimate owner hold is not a stall. Extend coverage to database contention, quota resets, missing worktrees, stale bases and concurrent landings.

**Reads with:** [Scripted workers](./tillr-scripted-fakes.md) and [landing principles](./landing-principles.md).
