---
title: "A red trunk proof is repaired even while newer landings keep touching the failing check's inputs — build plan"
status: accepted
stage: DECIDED
updated: 2026-11-30
planning-actions: none
summary: "Three-task implementation plan for trunk-repair-on-moving-trunk.md under per-step question holds (OQ-PR8): unheld Tasks s1 and s2 build and squash automatic reverts on confirmedRedTip (D-TRM1), eliminate unverified input-touch deferrals and unproved trunk-repair.json records (D-TRM2), and emit per-case go-test:<module>:<pkg>:<TestName> HeavyChecks with declaration-suite green-proof resolution (D-TRM3), while Task s3 waits on OQ-TRM1 for optional GatePassed red-heavy-check holds."
depends-on:
  - trunk-repair-on-moving-trunk.md
vantage:
  status-chip: true
---

# A red trunk proof is repaired even while newer landings keep touching the failing check's inputs — build plan

**Design:** [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md)
**Design stamped at:** `67d90a0a3d378617224b210840a8c1dc9571bda6`

Companion build plan for [A red trunk proof is repaired even while newer landings keep touching the failing check's inputs](./trunk-repair-on-moving-trunk.md) ([Section 2](./trunk-repair-on-moving-trunk.md#2-mechanism-settled-under-recorded-rulings-d-trm1d-trm3) and [Section 3](./trunk-repair-on-moving-trunk.md#3-remaining-policy-choice-and-landing-principles-check)). Every task boundary, item identifier, seat, dependency edge, verification command, and acceptance criterion here is a designer decision (`[designer]`), never an owner ruling, and the owner may overturn any of them. Under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) ([per-step question holds](./tillr-per-step-question-holds.md)), Tasks `s1` ([`D-TRM1`](./trunk-repair-on-moving-trunk.md#D-TRM1), [`D-TRM2`](./trunk-repair-on-moving-trunk.md#D-TRM2)) and `s2` ([`D-TRM3`](./trunk-repair-on-moving-trunk.md#D-TRM3)) hold under both options of [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) and wait on no open question, while Task `s3` waits on [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1).

## Orientation notes for builders

- **`TestArchitecture` in `tools/tillr-drain`:** Every task touching `tools/tillr-drain` must satisfy [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go): add zero new non-test `.go` files in `tools/tillr-drain/drain/` outside `drainAllowlist` (put helpers in `internal/gatespans/`, `heavyrun/`, or `fixer/`), keep `*_bridge.go` and `*_aliases.go` wrappers at `<= 10` lines, and keep `struct Loop` within `maxLoopFields` (`159`) and `maxLoopMutexes` (`26`). Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before committing.
- **Classification scan invariants:** Keep `HeavyRunner.RetainRedRepairs` in [`tools/tillr-drain/heavyrun/heavy_attribution.go`](../../tools/tillr-drain/heavyrun/heavy_attribution.go) (checked by `classification_scan_test.go` in `tools/gate`, `tools/tillr-gate`, and `tools/tillr-drain/drain`) and route check status decisions through `ClassifyCheck` / `classifyCheck`.
- **Single-check return invariant when `only != ""`:** Both `HeavyRunner.OneLogged` ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go)) and `ProcessSteps.JudgeRequired` ([`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)) require `len(checks) == 1 && checks[0].CheckID == id` when `JudgeHeavy(ctx, cfg, dir, id)` runs a single named selector (`only != ""`). Split declaration Go suites into `go-test:<module>:<pkg>:<TestName>` checks **only** during full-tier proofs (`only == ""`).
- **Formatting and pack sync:** Stage new files with `git add` before running `just format`, and run `just pack-sync` in the same commit whenever any path under `tools/tillr*` changes.

## Tasks

### Task s1: Build and squash automatic reverts on `confirmedRedTip` and remove unverified input-touch deferrals

Implement [`D-TRM1`](./trunk-repair-on-moving-trunk.md#D-TRM1) and [`D-TRM2`](./trunk-repair-on-moving-trunk.md#D-TRM2) ([`trunk-repair-on-moving-trunk.md` Section 2.2](./trunk-repair-on-moving-trunk.md#22-build-and-squash-automatic-reverts-on-confirmedredtip-d-trm1) and [Section 2.3](./trunk-repair-on-moving-trunk.md#23-proved-pass-only-retainredrepairs-and-truthful-trunk-repairjson-d-trm2)) across [`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go), [`tools/tillr-drain/heavyrun/heavy_attribution.go`](../../tools/tillr-drain/heavyrun/heavy_attribution.go), [`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go), and [`tools/tillr-drain/fixer/trunk_repair.go`](../../tools/tillr-drain/fixer/trunk_repair.go).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./heavyrun ./fixer -run 'Revert|RetainRedRepairs|DeferredRepair|TrunkRepair' && go -C tools/tillr-drain test ./drain -run 'Revert|TrunkRepair|ClassificationScan' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-gate test . -run 'ClassificationScan' && go -C tools/gate test . -run 'ClassificationScan' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `HeavyRunner.offerRevert` ([`tools/tillr-drain/heavyrun/heavy.go`](../../tools/tillr-drain/heavyrun/heavy.go)) removes `r.requireCurrentTip(ctx, tip)` (`"trunk advanced beyond the proved commit"`), `Loop.revertFromGateReplay` ([`tools/tillr-drain/drain/heavy_revert.go`](../../tools/tillr-drain/drain/heavy_revert.go)) removes the `currentTip != tip` refusal (`"trunk advanced beyond the confirmed red commit"`), and `Loop.revertLanding` plus `Loop.buildRevert` build, commit (`-m 1` when `landing` has multiple parents), gate once, and replay attributed checks on `confirmedRedTip` (`Candidate.BaseSHA = confirmedRedTip`, preserving `tip` in `(proof of <tip>)` and `record.Tip`), squashing onto `ObservedTrunk` via `landWithActions` (`Trunk.Squash`) without re-gating if `main` advances again without repairing the check.
  - **c2:** `HeavyRunner.RetainRedRepairs` ([`tools/tillr-drain/heavyrun/heavy_attribution.go`](../../tools/tillr-drain/heavyrun/heavy_attribution.go)) removes `case len(check.Reads) != 0:` (`"newer commits touched a declared input"`) and `priorDeferredChecks`; when `run.TipSHA != tip && ancestor && len(paths) > 0 && !check.GoTimedOut && check.Stalls < 2`, it runs `r.Replay(ctx, tip, check.CheckID, ...)` for `len(check.Reads) == 0` checks and for non-`go-test-*` checks whose `check.Reads` intersects `paths`, superseding a failure only when `err == nil && !red` (`"the focused check passed on the advanced trunk"`) and keeping unpinnable `go-test-*` suite checks immediately without a second multi-shard suite replay.
  - **c3:** `RetainRedRepairs` calls `fixer.RecordTrunkRepair` only when `ancestor` holds and `r.Replay` proved a pass (`reason == "the focused check passed on the advanced trunk"`), and `fixer.DeferredRepairPrefixes` ([`tools/tillr-drain/fixer/trunk_repair.go`](../../tools/tillr-drain/fixer/trunk_repair.go)) extracts commit prefixes only when `<reason>` is `"the focused check passed on the advanced trunk"`, ignoring historical `"newer commits touched a declared input"` and `"trunk was rewritten"` notes so `RecordedTrunkRepair` and `preRebaseRepairedTrunk` never treat unproved commits as trunk repairs.
  - **c4:** Automated tests in `tools/tillr-drain/{heavyrun,fixer,drain}` verify moved-tip revert landing through both `offerRevert` and `revertFromGateReplay`, second-advance `Trunk.Squash` landing without re-running `Steps.Gate`, conflict refusal falling back to `fixer-main-<sha>`, immediate `r.Fix` filing with untouched `trunk-repair.json` when newer commits touch `check.Reads` without passing `r.Replay`, and proved-pass supersession; `TestArchitecture`, `ClassificationScan` tests, `just format`, and `just pack-sync` pass.

### Task s2: Split failed declaration Go suites into per-case `go-test:` `HeavyCheck`s and resolve declaration green proofs

Implement [`D-TRM3`](./trunk-repair-on-moving-trunk.md#D-TRM3) ([`trunk-repair-on-moving-trunk.md` Section 2.1](./trunk-repair-on-moving-trunk.md#21-decision-boundary-with-trunk-proof-per-test-flaky-judgmentmd) and [Section 2.4](./trunk-repair-on-moving-trunk.md#24-per-case-go-test-splitting-on-declaration-go-suites-and-declaration-suite-green-proof-resolution-d-trm3)) across [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go), [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go), and [`tools/tillr-drain/fixer/fixer_resolve.go`](../../tools/tillr-drain/fixer/fixer_resolve.go).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/gatespans ./fixer ./heavyrun -run 'GoSuite|Focused|JudgeHeavy|Proof|Fixer' && go -C tools/tillr-drain test ./drain -run 'Heavy|Fixer|Revert' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `DeclarationGoSuiteFailures` in [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go) and `JudgeHeavy` (`only == ""`) plus `runFocusedFailingTests` in [`tools/tillr-drain/internal/gatespans/heavy_steps.go`](../../tools/tillr-drain/internal/gatespans/heavy_steps.go) emit one `HeavyCheck` per failing `go-test:<module>:<pkg>:<TestName>` selector (`Reads: nil`, per-test log written under `<laneRoot>/.rolling/logs/<rev>/` on `LogPath` and `LogRef`, and `GoTimedOut = true` when output contains Go's test-timeout panic or runtime deadlock per [`D-GR31`](../reference/gate.md#D-GR31)) whenever `check.Stalls < 2` and `ExtractNamedGoFailingTests` names all failures, falling back to the single parent `suite` `HeavyCheck` when `ExtractNamedGoFailingTests` returns `nil` ([`D-TPF7`](./trunk-proof-per-test-flaky-judgment.md#33-a-failure-that-cannot-be-pinned-to-one-test-d-tpf7)) and preserving single-check returns (`len(checks) == 1 && checks[0].CheckID == only`) whenever `only != ""`.
  - **c2:** `GoSuiteProofIDs` / `CheckProof.Passed` and `ReadCheckProofs` in [`tools/tillr-drain/fixer/fixer_resolve.go`](../../tools/tillr-drain/fixer/fixer_resolve.go) (and [`tools/tillr-drain/internal/gatespans/heavy_go.go`](../../tools/tillr-drain/internal/gatespans/heavy_go.go)) recognize both declaration suite IDs (`"go-test-" + <slug>` for `tools/<slug>`, including `go-test-gate` and `go-test-tillr*`) and legacy `"go-tool/" + <slug> + "-s-whole-suite-passes"`, loading `<p.Commit>:tools/gate/disabled-tests.json` via `disabledtests.Decode` onto `CheckProof.Disabled` so a whole-suite `go-test-*` pass covers `go-test:<module>:<pkg>:<TestName>` only when that test was not disabled at `p.Commit`.
  - **c3:** Unit and integration tests in `tools/tillr-drain/{internal/gatespans,fixer,drain}` verify per-case `go-test:` emission from both initial `JudgeHeavy` (`only == ""`) runs and `runFocusedFailingTests` reruns, single-check return when `only == "go-test-tillr-drain"`, `GoTimedOut` propagation without solo replay, build-failure whole-suite fallback, and `CheckProof.Passed` resolving an enabled `go-test:` fixer from `"go-test-tillr-drain"` while refusing to resolve a test listed in `disabled-tests.json` at `p.Commit`; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task s3: Hold `GatePassed` candidates intersecting active red heavy checks if Option B is ruled

Carry out the owner's ruling on [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) ([`trunk-repair-on-moving-trunk.md` Section 3](./trunk-repair-on-moving-trunk.md#3-remaining-policy-choice-and-landing-principles-check)): if Option B is chosen, extend `Loop` post-gate settlement ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go)) to evaluate non-remedy `GatePassed` candidates against active red heavy checks (`heavy.json` / open `fixer-main-*`); if Option A is chosen, reconciliation marks this task `Cancelled by ruling` and promotes [`trunk-repair-on-moving-trunk.md`](./trunk-repair-on-moving-trunk.md) to `stage: BUILT` once `s1` and `s2` land.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** s1, s2
- **Waits on questions:**
  - [`docs/design/trunk-repair-on-moving-trunk.md#OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1) — chooses whether GatePassed candidates continue landing freely across heavy-check reads under Option A, which cancels this task, or run active red heavy checks on intersecting diffs and hold on trunk-already-red under Option B
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TrunkAlreadyRed|GatePassed|Heavy' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Under Option B of [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1), when `heavy.json` or an open `fixer-main-*` names an active red heavy check `K`, `Loop` post-gate settlement promotes non-remedy `GatePassed` candidates whose changed paths are disjoint from `K`'s declared `reads` (`pass-inherited`) and runs `K` (or its active `go-test:` failing selectors) on intersecting candidates before landing.
  - **c2:** Under Option B of [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#OQ-TRM1), an intersecting `GatePassed` candidate that passes `K` lands and resolves or updates the remedy state, whereas one on which `K` still fails is held `blocked` with `WaitingOn: item:<fixerID>` (`trunk-already-red`) naming the intersecting paths.
  - **c3:** Automated tests in `tools/tillr-drain/drain` cover disjoint `GatePassed` landing, intersecting `GatePassed` hold behind `fixer-main-<sha>`, and intersecting `GatePassed` landing when the candidate repairs `K`, with `TestArchitecture`, `just format`, and `just pack-sync` clean.
