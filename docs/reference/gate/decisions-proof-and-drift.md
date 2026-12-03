---
title: "The gate — decisions on after-merge proof, lane bases, fixers, and drift"
status: accepted
stage: CURRENT
verified: 2026-12-03
depends-on:
  - ../gate.md
tags: [gate, proof, lane-base, fixer, drift, decisions, reference]
summary: "Designer decisions covering after-merge proof, lane bases, trunk fixers, and upstream drift."
vantage:
  status-chip: true
---

# The gate — decisions on after-merge proof, lane bases, fixers, and drift

Topic file extracted from [`docs/reference/gate.md`](../gate.md#the-designers-decisions).

Every row below is a designer's decision (or an implementer's decision where noted; where a
row or part of a row was later confirmed by the owner in [Settled by the owner](./owner-rulings.md#settled-by-the-owner),
the row links to that ruling, and any unruled engineering detail remains the designer's for
the owner to overturn).

| ID | Decision | Date | Stated in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-GR12"></a>`D-GR12` | A question about a moving upstream belongs in a drift probe that files an item and never moves or holds `refs/tillr/green`. Rejected: keeping it as a commit check. | 2026-11-15 | [Known gaps](./known-gaps.md), [Upstream drift](../gate.md#upstream-drift) | No |
| <a id="D-GR25"></a>`D-GR25` | Lists the five built cases in [`tools/tillr-drain/internal/lanepool/lane_base.go`](../../../tools/tillr-drain/internal/lanepool/lane_base.go) where `lane_base: green` differs from the literal words of [`D-GR24`](./owner-rulings.md#D-GR24); ruled on 2026-11-25 by the owner in [`OQ-GR5`](./owner-rulings.md#OQ-GR5) (Option A) so all five built cases stand as amendments to [`D-GR24`](./owner-rulings.md#D-GR24), with the owner calling it not high stakes and leaving it to the coordinating agent to decide again if the answer changes (and each case's behavior under `lane_base: tip` stated in [After-merge proof and the green pointer](../gate.md#after-merge-proof-and-the-green-pointer)). Rejected: changing them silently against the request that carried `D-GR24`. | 2026-11-21; ruled 2026-11-25 ([`OQ-GR5`](./owner-rulings.md#OQ-GR5)) | [After-merge proof and the green pointer](../gate.md#after-merge-proof-and-the-green-pointer), [`OQ-GR5`](./owner-rulings.md#OQ-GR5) | Yes |
| <a id="D-GR35"></a>`D-GR35` | Under the worktree registry lock it holds, the heavy runner unlocks a stale locked registration of its own proof worktree (`unlockRegisteredWorktree`), logs the path, lock reason and lock mtime, and continues with remove and add, recording the original lock's cause as not established. Rejected: `git worktree prune` (touches other worktrees), `git worktree add --force --force` (overrides unrecorded), or blaming in-place restart against the code. | 2026-11-21 | [After-merge proof and the green pointer](../gate.md#after-merge-proof-and-the-green-pointer) | Yes |
| <a id="D-FG1"></a>`D-FG1` | A trunk fixer's gate is the ordinary gate over its own diff plus the checks it names, run on its tree. No range since the last green is read. Keeping an untiered range is rejected: its cost grows with the red range. | 2026-11-24 | [The trunk fixer's gate](../gate.md#the-trunk-fixers-gate) | Yes |
| <a id="D-FG2"></a>`D-FG2` | A fixer stays excluded from acquittal only for the checks it names. For any other check it is judged as any candidate is, except that it is never held behind itself or behind a fixer that waits on it. A second fixer for the same commit is rejected. | 2026-11-24 | [The trunk fixer's gate](../gate.md#the-trunk-fixers-gate) | Yes |
| <a id="D-FG3"></a>`D-FG3` | A `patch-branch-inv2` check red on a candidate and its base with the same refusal against the same target ref, on a candidate that does not touch the fork, is drift: the candidate lands with the failure inherited and one rebase request per fork and release is filed. The lander never rebases and never writes the pin file; the operator takes no step. | 2026-11-24 | [Upstream drift](../gate.md#upstream-drift) | Yes |
| <a id="D-FG4"></a>`D-FG4` | A fork check that could not judge is neither drift nor a verdict, and no gate answer files a tooling-defect item. | 2026-11-24 | [Upstream drift](../gate.md#upstream-drift) | Yes |
| <a id="D-FG5"></a>`D-FG5` | The queue, the affected candidates and the operator's surfaces are told of drift by the rebase request and one loop line. | 2026-11-24 | [Upstream drift](../gate.md#upstream-drift) | Yes |
