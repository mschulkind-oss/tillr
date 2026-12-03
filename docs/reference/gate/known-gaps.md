---
title: "The gate — known gaps"
status: accepted
stage: CURRENT
verified: 2026-12-03
depends-on:
  - ../gate.md
tags: [gate, checks, gaps, reference]
summary: "Known gaps in the gate: stall recovery scope, trusted reads declarations, shadow tier naming, and the unbuilt upstream drift probe."
vantage:
  status-chip: true
---

# Known gaps

Topic file extracted from [`docs/reference/gate.md`](../gate.md#known-gaps).

- **The drain's stall re-gate and `gate-stalled` hold are the only stall recovery.** A stalled
  check in `just done` is reported as "could not judge" and nothing re-runs it.
- **`reads` is trusted.** Nothing verifies that a check reads only what it declares, and
  git-ignored inputs are outside every fingerprint.
- **`shadow` reads only the tier names `landing` and `rolling`**, which no declaration file
  carries, so against a declaration directory it measures every planned check as one tier.
- **No drift probe ([`D-GR12`](./decisions-proof-and-drift.md#D-GR12)).** [Upstream drift](../gate.md#upstream-drift) belongs by
  design in a probe that files an item and never moves or holds `refs/tillr/green`, rather
  than in a commit check, but no probe exists: drift is seen only when a change reaches a
  fork's `patch-branch-inv2` check, and nothing looks for it at loop start or after a landing
  that changes a pack declaration (`rg -n 'drift.probe|driftProbe|DriftProbe' tools -g '*.go'`
  returns nothing). A fork that follows a branch head or commits a series directory has no
  queue route for its rebase.
