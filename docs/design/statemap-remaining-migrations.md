---
title: "Finish state-machine migrations without duplicating state"
status: draft
stage: DESIGN
next: "Inventory active writers and readers, then sequence one migration at a time."
tags: [tillr, correctness]
---

# Finish state-machine migrations without duplicating state

**Status:** Design brief, 2026-12-14. Not a build plan.

A run or lane can expose two answers to the same state question. Before removing a column, show whether the fields describe the same fact or independent facts such as retention and availability. Preserve both meanings when they differ.

## First case

Start with runs and lanes in `tools/tillr-run/run/machines.go`. Compare old and new reads on retained, active and interrupted records. Specify migration, restart and rollback behavior before changing the store. Check Observatory item and node projections against the same examples.

## Evidence and follow-up

Inventory bridge delivery, conflict and rewrite calls, audit cycles and post-gate review. For each, identify the remaining handwritten transitions, check whether a generated router already governs them, and test parity before retiring a second implementation. Include recurring checks for drift. Do not regenerate the 15 existing specifications as new work.

**Reads with:** [Core migration inventory](../tillr/roadmap.md#milestone-statemap-core-drain-migrations) and [liveness plan](./statemap-liveness-plan.md).
