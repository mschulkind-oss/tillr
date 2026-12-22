---
title: "Prevent heavy trunk proof from self-triggering cascading quarantine commits - implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-22
planning-actions: none
depends-on:
  - trunk-proof-quarantine-cascade.md
summary: "Built on main in d116175c615a: tpqc1 adds the shared trunk-proof quarantine trailer predicate, skips quarantine tips in cadence and HeavyRunner, refuses cascading landDisabledTests actions, and locks the behavior with targeted regression tests. Zero build tasks remain."
---

# Prevent heavy trunk proof from self-triggering cascading quarantine commits - implementation plan

**Design:** [`trunk-proof-quarantine-cascade.md`](./trunk-proof-quarantine-cascade.md)
**Tree verified at:** `3537bed9b836` (2026-12-22)

All decisions ([`D-TPQC1`](./trunk-proof-quarantine-cascade.md#D-TPQC1)–[`D-TPQC4`](./trunk-proof-quarantine-cascade.md#D-TPQC4)) are designer's decisions open to owner overturn. Task `tpqc1` landed in `d116175c615a` on 2026-12-15; both this plan and its design are at `stage: BUILT`, with zero build work remaining.

## Landed baseline

- **Shared recorded fact:** [`tools/tillr-drain/heavy/heavy.go`](../../tools/tillr-drain/heavy/heavy.go) defines `DisableTrailer` and `IsTrunkProofDisableCommit`. The helper trims the input, reads Git's native `%(trailers:key=Tillr-Disabled-By,valueonly)` field, and recognizes `trunk-proof` with an optional SHA suffix. [`tools/tillr-drain/internal/heavyproof/heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go) re-exports the predicate for existing internal callers.
- **Cadence seam:** [`heavycadence.CheckDue`](../../tools/tillr-drain/internal/heavycadence/repairs.go) and [`heavycadence.ShouldRun`](../../tools/tillr-drain/internal/heavycadence/cadence.go) check the predicate before normal every-landing or cadence decisions and return `false, "trunk-proof-disable-commit"`. A Git-read error fails open to normal evaluation.
- **Runner seam:** [`HeavyRunner.RunAttempt`](../../tools/tillr-drain/heavyrun/heavy.go) skips a quarantine tip on entry and after a proof advances `main`, so the quarantine commit the proof itself landed cannot become the next iteration's work.
- **Defense in depth:** [`Loop.landDisabledTests`](../../tools/tillr-drain/drain/heavy_revert.go) refuses a quarantine `run.TipSHA` before checking failures, filing a mechanic job, or creating the disable worktree.
- **Regression coverage:** [`tools/tillr-drain/internal/heavycadence/cadence_test.go`](../../tools/tillr-drain/internal/heavycadence/cadence_test.go) covers quarantine, prose-negative, and manual-edit cases. [`TestTrunkProofDisableCommitDoesNotCascade`](../../tools/tillr-drain/drain/heavy_disable_test.go) covers runner and cadence skips, direct quarantine refusal, no cascading fixer or commit, and normal proof of a subsequent manual edit. [`TestTheTrunkProofListsAFailedTestInOneLandedCommit`](../../tools/tillr-drain/drain/heavy_disable_test.go) now keeps `GreenRef` at the proved non-quarantine commit.

The landing introduced no binary, store schema, `Loop` field, mutex, cooldown, timer, or landing counter, and synchronized the implementation into the pack mirror.

## Verification

Verified on `3537bed9b836` (2026-12-22):

- `go -C tools/tillr-drain test -timeout 60s ./internal/heavycadence -run '^TestShouldRunAndCheckDueSkipTrunkProofDisableCommit$'`
- `go -C tools/tillr-drain test -timeout 60s ./drain -run '^TestTrunkProofDisableCommitDoesNotCascade$'`

## Tasks

None - `tpqc1` is built and landed. Its criteria are satisfied by the shared predicate, both scheduling guards, the `landDisabledTests` refusal, regression tests, and synchronized pack mirror in `d116175c615a`.
