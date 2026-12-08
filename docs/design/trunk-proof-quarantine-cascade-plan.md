---
title: "Prevent heavy trunk proof from self-triggering cascading quarantine commits — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - trunk-proof-quarantine-cascade.md
summary: "Surveyed at commit d53651fb72a6: single-commit build slice (tpqc1) adding heavyproof.IsTrunkProofDisableCommit, skipping Tillr-Disabled-By: trunk-proof tips in heavy proof scheduling and Loop.landDisabledTests, and adding unit tests in tools/tillr-drain with zero open-question waits."
---

# Prevent heavy trunk proof from self-triggering cascading quarantine commits — implementation plan

**Design:** [`trunk-proof-quarantine-cascade.md`](./trunk-proof-quarantine-cascade.md)
**Tree surveyed at:** `d53651fb72a6` (2026-12-08)

All decisions ([`D-TPQC1`](./trunk-proof-quarantine-cascade.md#D-TPQC1)–[`D-TPQC4`](./trunk-proof-quarantine-cascade.md#D-TPQC4)) are designer's decisions (synthesized from the filed request and standing rules), which the owner may overturn. Task `tpqc1` waits on zero open questions.

## Ground truth on HEAD (`d53651fb72a6`)

- **`tools/tillr-drain/internal/heavyproof/heavy_revert.go`** defines `const DisableTrailer = "Tillr-Disabled-By"`.
- **`tools/tillr-drain/internal/heavycadence/repairs.go`** (`CheckDue`) and **`tools/tillr-drain/internal/heavycadence/cadence.go`** (`ShouldRun`) decide whether heavy proof is due for a tip; `CheckDue` returns `true` for `release-mode` and `!policy.Enabled()` (`every-landing`) before calling `ShouldRun`.
- **`tools/tillr-drain/heavyrun/heavy.go`** (`HeavyRunner.RunAttempt`) reads `newest` from `r.Trunk` right after `r.Report(run)` (which invokes `Loop.landDisabledTests`) and loops immediately whenever `newest != tip`.
- **`tools/tillr-drain/drain/heavy_revert.go`** (`Loop.landDisabledTests`) calls `checksStillRedAtTip`, `fileMechanicJob`, and lands `chore(gate): disable tests that failed the trunk proof of <short>` with `Tillr-Disabled-By: trunk-proof <run.TipSHA>` without checking whether `run.TipSHA` already carries that trailer.
- **`tools/tillr-drain/drain/heavy_disable_test.go`** (`TestTheTrunkProofListsAFailedTestInOneLandedCommit`) currently asserts `GreenRef == tip` because `RunAttempt` previously looped immediately onto the disable commit.

## Map and traps

- **`CheckDue` short-circuits before `ShouldRun`:** Place the `IsTrunkProofDisableCommit` check before both `ReadReleaseMode` and `!policy.Enabled()` in `CheckDue` (and before `releaseMode` / `!policy.Enabled()` in `ShouldRun`) so `every-landing` and release-mode drains also skip quarantine tips.
- **`HeavyRunner.RunAttempt` internal loop:** Guard `RunAttempt` both on entry (`tip != base`) and after `r.Report(run)` (`newest != tip`), otherwise `RunAttempt` bypasses `CheckDue` and self-triggers on the disable commit it just landed.
- **`TestTheTrunkProofListsAFailedTestInOneLandedCommit`:** Update its `GreenRef` assertion to expect `GreenRef == proved` (the non-quarantine commit) rather than `tip` (the newly landed disable commit).
- **`TestArchitecture` in `tools/tillr-drain`:** Do not add a new domain `.go` file in `tools/tillr-drain/drain/` (put `IsTrunkProofDisableCommit` in `tools/tillr-drain/internal/heavyproof/heavy_revert.go`), keep `*_bridge.go` wrappers at most 10 lines, and do not add fields or mutexes to `struct Loop`.
- **Formatting and pack mirror:** Stage new/edited files, run `just format`, then run `just pack-sync` and verify with `go run -C tools/tillr ./cmd/pack-sync-check`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task tpqc1: Skip `Tillr-Disabled-By: trunk-proof` commits in heavy proof scheduling and refuse cascading quarantine commits in `landDisabledTests`

Add `IsTrunkProofDisableCommit(ctx context.Context, root, sha string) (bool, error)` in [`tools/tillr-drain/internal/heavyproof/heavy_revert.go`](../../tools/tillr-drain/internal/heavyproof/heavy_revert.go) keyed on `DisableTrailer` ([Section 2.1](./trunk-proof-quarantine-cascade.md#21-shared-trailer-predicate-d-tpqc1), [`D-TPQC1`](./trunk-proof-quarantine-cascade.md#D-TPQC1)). Update [`heavycadence.CheckDue`](../../tools/tillr-drain/internal/heavycadence/repairs.go), [`heavycadence.ShouldRun`](../../tools/tillr-drain/internal/heavycadence/cadence.go), and [`HeavyRunner.RunAttempt`](../../tools/tillr-drain/heavyrun/heavy.go) to skip a trunk tip carrying `Tillr-Disabled-By: trunk-proof` without skipping manual commits that edit `disabled-tests.json` without that trailer ([Section 2.2](./trunk-proof-quarantine-cascade.md#22-heavy-proof-scheduling-skips-trunk-proof-quarantine-tips-d-tpqc2), [`D-TPQC2`](./trunk-proof-quarantine-cascade.md#D-TPQC2)). Update [`Loop.landDisabledTests`](../../tools/tillr-drain/drain/heavy_revert.go) to refuse filing a mechanic job or landing a new `chore(gate): disable tests...` commit when `run.TipSHA` carries `Tillr-Disabled-By: trunk-proof`, with no cooldown, timer, or counter ([Section 2.3](./trunk-proof-quarantine-cascade.md#23-refuse-cascading-quarantine-commits-in-looplanddisabledtests-d-tpqc3), [`D-TPQC3`](./trunk-proof-quarantine-cascade.md#D-TPQC3)). Add unit tests in `tools/tillr-drain/internal/heavycadence/cadence_test.go` and `tools/tillr-drain/drain/heavy_disable_test.go`, align `TestTheTrunkProofListsAFailedTestInOneLandedCommit` ([Section 2.4](./trunk-proof-quarantine-cascade.md#24-unit-tests-and-existing-test-alignment-d-tpqc4), [`D-TPQC4`](./trunk-proof-quarantine-cascade.md#D-TPQC4)), and run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./internal/heavycadence -run '^TestShouldRun' && go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test.*(Disabled|ListsAFailedTest|RefusedList|Quarantine)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Heavy proof scheduling in `tools/tillr-drain` (`heavycadence.CheckDue`, `heavycadence.ShouldRun`, and `HeavyRunner.RunAttempt`) ignores a trunk tip commit carrying the `Tillr-Disabled-By: trunk-proof` trailer when deciding whether `main` has a new unproved landing to prove, so landing a quarantine commit never immediately triggers another heavy proof (while manual commits editing the disabled-tests file without that trailer still trigger proof normally).
  - **c2:** `Loop.landDisabledTests` in `tools/tillr-drain/drain/heavy_revert.go` refuses to file a mechanic job or land a new `chore(gate): disable tests...` commit when `run.TipSHA` itself carries the `Tillr-Disabled-By: trunk-proof` trailer, preventing cascading quarantine commits using a recorded commit fact with no cooldown, timer, or landing counter.
  - **c3:** Unit tests in `tools/tillr-drain` prove that a `Tillr-Disabled-By: trunk-proof` commit does not trigger a follow-up heavy proof, cascading `chore(gate): disable tests...` commit, or cascading `fixer-main-*` filing, while a manual commit editing `disabled-tests.json` without that trailer still triggers heavy proof normally.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, the targeted `internal/heavycadence` and `drain` tests, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` all pass cleanly.
