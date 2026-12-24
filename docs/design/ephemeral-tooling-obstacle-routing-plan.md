---
title: "Route transient and ad-hoc lane shell command failures back to the worker - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
depends-on:
  - ephemeral-tooling-obstacle-routing.md
tags: [tillr, drain, tooling, obstacles, plan]
summary: "Audit the delivered D-ETO1/D-ETO2 implementation, add an explicit end-to-end behavioral matrix for both routing entry points and repeat identity, repair only demonstrated drift, and keep source and pack mirror synchronized."
---

# Route transient and ad-hoc lane shell command failures back to the worker - implementation plan

**Design:** [`ephemeral-tooling-obstacle-routing.md`](./ephemeral-tooling-obstacle-routing.md)  
**Plan scope:** `tools/tillr-drain/internal/triage/`, `tools/tillr-drain/drain/`, mirrored files under `yolo-packs/tillr/files/local/share/tillr/tillr-drain/`, and this design's companion-plan/document closure prose.

The implementation named by [`D-ETO1`](./ephemeral-tooling-obstacle-routing.md#D-ETO1) and [`D-ETO2`](./ephemeral-tooling-obstacle-routing.md#D-ETO2) is present on the surveyed base in `4b8e467e`, with lane `HeadSHA` preserved in `380d300c` and the later unreproducible-command boundary from `fc93bb2c` retained. The design seat has reconciled [`ephemeral-tooling-obstacle-routing.md`](./ephemeral-tooling-obstacle-routing.md) to reflect those delivered changes and the current no-owner-hold escalation path, so build tasks audit and complete regression coverage without editing the settled design document. Any audit finding that contradicts the design is fixed in source and its pack mirror.

## Ground truth and boundaries

- `IsEphemeralToolingCommand` unwraps at most one leading safe working-directory wrapper (`UnwrapSafeWorkingDirWrapper`: `cd [-L|-P|--] <dir> && <inner>` or `env -C/--chdir <dir> [KEY=VALUE ...] [--] <inner>` with a deterministic non-temp, non-scratch `<dir>` free of shell metacharacters, expansions, and substitutions; chained wrappers stay ephemeral) before applying the four structural rules: expanded shell/git/POSIX utility names, quote-aware unquoted compound shell syntax (including `&`/`&&`), inline interpreter invocations, and temporary or lane-scratch script paths. The 2026-12-23 safe working-directory wrapper revision (Flapboard `TILLR-487`) is tracked by its own filed request; `Task eto1` and `Task eto2` below cover the initial four-class matrix and repeat-ladder proof.
- The two routing entry points are `triage.RouteObstacle` and `(*Loop).holdToolingDefect`. Both must return ephemeral/ad-hoc commands (including safe cwd wrappers around ad-hoc inner commands and unsafe compound wrappers) to the reporting worker through `RefusalNoOp` with `EphemeralToolingEvidenceKey` before repository-path eligibility or defect filing.
- `holdToolingDefect` must preserve working-method interception ahead of ephemeral classification. Neither entry point may write a defect item, `drain.obstacle-hold`, or a defect wait for a command in any of the four ephemeral classes.
- Repository build/test tools (bare or inside a single safe working-directory wrapper whose `<dir>` resolves inside the repository/worktree), quoted pipes in repository-tool arguments, repository script paths, interpreter module invocations, and other non-ephemeral tools retain the existing defect (with bare/wrapped deduplication, and the first report's full whitespace-normalized command and its evidence up to `DefectEvidenceLimit` in the defect criterion) or out-of-repository/unreproducible hold behavior.
- Repeat handling remains the existing `repeatedEnding` identity check: the same producer, `RefusalNoOp`, and normalized `EphemeralToolingEvidenceKey` is a repeat. The plan adds no counter, timer, schema field, flag, or special retry branch.
- Any source edit under `tools/tillr-drain/` runs `just format` and `just pack-sync` in the same writing task and commits the corresponding `yolo-packs/tillr/` files.

## Verification contract

Classifier-only evidence is not sufficient: the four-class routing matrix must run through both `RouteObstacle` and `holdToolingDefect`, and the store-level assertions must observe the absence of generated items, holds, and waits. Likewise, normalizing the key and hashing refusal details in isolation does not prove repeat detection; the repeat test must pass two actual `RefusalNoOp` endings produced from `EphemeralToolingEvidenceKey` into `repeatedEnding` and assert the first run is named as the prior ending.

The positive routing matrix and the negative boundary controls are complementary. A passing classifier test must not excuse selected-example routing coverage, and a passing repeat test must not mask a defect, hold, or wait created by either refusal. Each task's `Verify` line therefore names both the behavior being exercised and the persistence boundary that must remain unchanged.

## Tasks

### Task eto1: Prove the classifier and both routing entry points with the full four-class matrix

Add or revise focused regression tests so the same table of representative commands is exercised by the classifier, `RouteObstacle`, and `(*Loop).holdToolingDefect`. The table must contain at least one example from every rule:

1. an expanded shell/git/POSIX utility;
2. an unquoted compound shell expression;
3. an inline interpreter one-liner; and
4. a `/tmp/`, `/var/tmp/`, or lane-scratch script path.

It must also contain negative controls for a repository build/test command, a repository script path, an interpreter `-m` invocation, and a repository-tool argument containing a quoted pipe.

The `RouteObstacle` table test must assert `Handled=true`, `Refused=true`, a non-empty refusal detail, `EphemeralToolingEvidenceKey(command, evidence)`, worker continuation through `ForgetSegment` and `AbandonFromBase`, and no call to `FileDefectItem`, `HoldBehindDefect`, or `RecordObstacleHold` for **each** of the four classes. The store-level `holdToolingDefect` table test must invoke that entry point separately for every class, assert a persisted `RefusalNoOp` with the same detail/key, and query the store to prove zero `defect-*` items, zero `drain.obstacle-hold` events, and no blocked-by/after wait on a defect. Keep focused controls proving working-method interception still runs first and that non-ephemeral repository tools still file a defect while unreproducible/out-of-repository tools retain their existing hold path. If a matrix row fails, fix the smallest source defect and synchronize the pack mirror.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/triage -run '^Test(IsEphemeralToolingCommandFourRuleMatrix|RouteObstacleEphemeralToolingFourRuleMatrix|RouteObstacleToolingOnRepoToolFilesDefect|RouteObstacleToolingUnreproducibleHoldsForOperator)$' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(HoldToolingDefectEphemeralFourRuleMatrixWritesNoDefectHoldOrWait|HoldToolingDefectPreservesWorkingMethodPrecedence|ToolingDefectConsumerRepoNeverFilesTillrLandGateDefect)$'`
- **Criteria:**
  - **c1:** The four `D-ETO1` classes pass through both `RouteObstacle` and `holdToolingDefect` as `RefusalNoOp` and use `EphemeralToolingEvidenceKey`.
  - **c2:** For every class and both entry points, the tests prove the absence of defect filing, obstacle holds, and defect waits; the store-level route also proves the item is not blocked on `defect-*`.
  - **c3:** Negative controls prove quoted repository-tool arguments, repository scripts, `-m` module invocations, build/test runners, and retained out-of-repository/unreproducible commands are not collapsed into the ephemeral route.
  - **c4:** Working-method interception remains before ephemeral classification, and the source and pack mirror are byte-equivalent after any correction.

### Task eto2: Prove normalized ephemeral refusals trip the existing repeat ladder

Add a focused drain test that runs the actual ephemeral-refusal path twice with command formatting and transient evidence detail differences that normalize to the same `EphemeralToolingEvidenceKey`. Persist or construct the first refusal, feed the second `RefusalNoOp` ending with the same producer and normalized key, and assert `repeatedEnding` identifies the first run as the identical repeat. Assert that a different normalized command or evidence is not a repeat. Query the store after both executions to prove zero generated defect items, zero obstacle holds, and zero defect waits so repeat escalation cannot bypass the no-defect carve-out; a standalone test of `endingEvidence` or refusal-detail hashing does not satisfy this task.

The design seat has already reconciled [`ephemeral-tooling-obstacle-routing.md`](./ephemeral-tooling-obstacle-routing.md) to record `D-ETO1` and `D-ETO2` as built, remove the obsolete "nothing built" statement, and describe the current no-owner-hold design/whale handling (`worker -> design -> whale`, with genuine owner policy calls routed only via designer-authored `OQ-*` open questions held on `question-open`). Do not edit the settled design document in this build task; verify that the companion plan validates, `TestArchitecture` passes, and source/pack parity passes alongside the new repeat-ladder test.

- **After:** eto1
- **Seat:** `build`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^TestEphemeralToolingNormalizedRefusalIsRepeatedEnding$' && go -C tools/tillr-drain test -timeout 60s ./internal/triage -run '^TestEphemeralToolingEvidenceKeyNormalizesTransientDetails$' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr-item run . sync --check-plan docs/design/ephemeral-tooling-obstacle-routing-plan.md --root ../.. --json && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Two ephemeral refusals with the same producer and normalized command/evidence key are recognized by `repeatedEnding`; distinct normalized evidence is not recognized as a repeat.
  - **c2:** The repeat test uses the actual ephemeral evidence-key producer rather than only testing `endingEvidence` or refusal-detail hashing in isolation.
  - **c3:** Both first and repeated outcomes retain the `D-ETO2` invariants of no defect item, no obstacle hold, and no defect wait.
  - **c4:** Without editing the settled design document, the companion plan validates, `TestArchitecture` passes, and source/pack parity passes alongside the repeat-ladder test.
