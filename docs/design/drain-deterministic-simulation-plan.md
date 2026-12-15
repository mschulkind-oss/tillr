---
title: "Drain replay and fuzzing: plan seed"
status: draft
stage: DESIGN
next: "Ground the approved design in the merged tree and complete the build handoff before implementation."
depends-on:
  - ./drain-deterministic-simulation.md
tags: [tillr, correctness]
---

# Drain replay and fuzzing: plan seed

**Status:** 2026-12-14. Notes from the [design proposal](./drain-deterministic-simulation.md).
The owner approved the design on 2026-12-14. This seed is not yet a build handoff;
the planner must complete it against the merged tree before implementation.

- [Prepared-candidate recovery](../../tools/tillr-drain/drain/recovery_landing_test.go)
  checks the tree and lease at verdict time. Its “seed B1” names a fixed sequence.
  [Ordinary and resumed recovery](../../tools/tillr-drain/drain/resume_settlement_test.go)
  adds a real child publisher. Building sibling tools and running Git costs more than a
  planner-only iteration.
- The [hook fixture](../../tools/tillr-drain/drain/hook_completion_test.go) uses the external
  `drain_test` package. The child publisher uses `drain` internals. Shared observations need
  to work from both sides of that boundary.
- The [notification parity test](../../tools/tillr-drain/drain/trigger_notify_test.go) steps
  fallback time but sorts projected events for comparison. That comparison loses causal order.
- [Planner retry fuzzing](../../tools/tillr-drain/drain/planner_retry_fuzz_test.go) and
  [graph policy fuzzing](../../tools/tillr-drain/internal/graphpolicy/fuzz_test.go) already
  encode sequential choices. Neither schedules process death or completion delivery.
