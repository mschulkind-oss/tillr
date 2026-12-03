---
title: "Shortening verify rounds: Implementation Plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - shortening-verify-rounds.md
summary: >
  Surveyed at commit 5185fe8fbe10: B3 and B4 are built on main (d90a0b77,
  d24bb8f0) and graduated to ../reference/tillr-verifier-judgment-across-rebase.md,
  and B7 is tracked in tillr-mechanic-escalation-plan.md (Task s6). Decomposes
  the remaining four build items from shortening-verify-rounds.md (D-VRS1,
  D-VRS3) into four build tasks (s1-s4) plus rework task s5 restoring --offer
  after merge commit d05fee40 dropped it, with zero open questions holding any task.
vantage:
  status-chip: true
---

# Shortening verify rounds: Implementation Plan

**Design:** [`shortening-verify-rounds.md`](./shortening-verify-rounds.md)
**Design stamped at:** `412a485c618209b7e315b5eace80cf349fe3dfad`
**Tree surveyed at:** `5185fe8fbe10` (2026-12-03)

The task cuts below implement the unbuilt and unplanned work from [`shortening-verify-rounds.md`](./shortening-verify-rounds.md) ([`D-VRS1`](./shortening-verify-rounds.md#D-VRS1) and [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3), designer's decisions from the 2026-12-01 request; the owner may overturn any of them). Zero open questions hold `s1`–`s5`.

## Ground Truth on HEAD

- **B1 and B2 (cheap checks before verify) are unbuilt on `HEAD` (`5185fe8fbe10`):** Task `s1` landed in `85cff693`, was inadvertently reverted by merge commit `d05fee40`, and `--live` was added in `95833c6a`, so `HEAD` lacks `--offer` (`rg -n 'offer-check|offer_checks|--offer' tools/` returns no matches). `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) has `--fast-tree`, `--heavy-tree`, and `--live` without `--offer`, [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) dispatches `verify` without a pre-verify `--offer` backstop, and rework task `s5` restores `--offer`.
- **B3 (worktree-free rebase tree-equivalence) is already built (`5185fe8fbe10`):** `RebasePreservesTree` and `InferPreUpgradeJudgedBase` are already implemented and tested in [`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves.go) and [`tools/tillr-drain/internal/joinmerge/rebase_preserves_test.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves_test.go).
- **B5 (twice-refused unfixed criterion escalation) is unbuilt (`5185fe8fbe10`):** `collectVerifyFeedback` and `verifyRepeatHold` in [`tools/tillr-drain/drain/verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go) still require exact `verifyFindingSnapshot` equality and route repeats to `verify-triage` (`"needs you"` / `"the operator"` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go)), while `EarlierFindingFates` (`Fate == "not-fixed"`) is advisory only.
- **B6 (pre-verify and all-kind `S1` split call) is unbuilt (`5185fe8fbe10`):** `MeasureCandidateSize` in [`tools/tillr-drain/internal/boundary/candidate_size.go`](../../tools/tillr-drain/internal/boundary/candidate_size.go) runs only at `RefusalVerifyNotDone`, and `verifierSplitCall` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) still returns `nil, nil` when `requestWordsFor == nil` or `repeatedFinding != ""`.

## Cross-plan coverage

Seven build items (`B1`–`B7`) are listed in [Section 7 of `shortening-verify-rounds.md`](./shortening-verify-rounds.md#7-build-items-that-follow). Three are already built or planned elsewhere and are intentionally excluded from `## Tasks` below so concurrent items do not collide:

- **B3 (`RebasePreservesTree` and `InferPreUpgradeJudgedBase`):** Already built on HEAD (`806bb501babf`) in [`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves.go).
- **B4 (verifier judgment carry-over across clean loop rebases, [`D-VRS2`](./shortening-verify-rounds.md#D-VRS2)):** Built on `main` (`d24bb8f0`) and graduated to [`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md), covering [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), and [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go).
- **B7 (post-settlement mechanic/design router for `distinct_failing_causes` and `non_converging_refusals`, [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3) Signal C):** Already planned as [`Task s6`](./tillr-mechanic-escalation-plan.md#task-s6-wire-the-unified-escalation-chain-router-and-drainescalated-store-events) in [`tillr-mechanic-escalation-plan.md`](./tillr-mechanic-escalation-plan.md) (`After: s1, s4`, `Waits on questions: none`), covering [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go).

## Map and Traps

- **Drain architecture ceiling (`TestArchitecture`):** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Place new helpers under `tools/tillr-drain/internal/` (never add new domain `.go` files directly in `tools/tillr-drain/drain/`), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and add zero fields or mutexes to `struct Loop`.
- **Pack mirror and formatting:** Stage new files first, run `just format`, and run `just pack-sync` in the same commit whenever `tools/tillr*` changes so `yolo-packs/tillr/` stays identical (`go -C tools/tillr run ./cmd/pack-sync-check`).
- **Hold rules and contract snapshots (`s3`):** When retiring `"needs you"` / operator holds on `verify-triage` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), regenerate [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/) snapshots (`TILLR_CONTRACT_UPDATE=1 go -C tools/tillr-drain test . -run TestContract`) and update [`tools/tillr-view`](../../tools/tillr-view/) (`TestWaitingEveryDrainReasonHasARule`) in the same commit.
- **Keep [`shortening-verify-rounds.md`](./shortening-verify-rounds.md) untouched across `s1`–`s4`:** Editing the design document changes its blob SHA and invalidates `**Design stamped at:**` while sibling tasks are in flight.

## Tasks

### Task s1: Add tillr-gate checks --offer cheap-check selector

Implement B1 ([Section 2.1](./shortening-verify-rounds.md#21-which-checks-count-as-cheap), [Section 2.2](./shortening-verify-rounds.md#22-where-cheap-checks-execute-and-why-two-seams-work-as-one), [`D-VRS1`](./shortening-verify-rounds.md#D-VRS1)): add `--offer` to `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) and the check-selection predicate in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), selecting all `tier: "fast"` checks matching `--scope-to-change` with zero manifest schema changes (optional per-check `"offer"` overrides stay owned by [`OQ-OCH1`](./tillr-offer-checks.md#OQ-OCH1)). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test . -run 'Test.*Checks|Test.*Offer|TestClassificationScanGoSites' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr-gate checks --offer` is accepted by `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), is mutually exclusive with `--fast-tree` and `--heavy-tree` (exiting non-zero on combination), and selects all checks with `tier == "fast"` matching `--scope-to-change` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) without requiring any new fields on existing manifests under [`tools/gate/checks/`](../../tools/gate/checks/).
  - **c2:** `--offer` preserves `treeFingerprint` caching for `scope: "tree"` checks under `<git-common-dir>/tillr-gate/results/` and existing `checkresult` pass/fail/unknown classification without acquiring `land.lock` or touching `.tillr/state.db`.
  - **c3:** When zero cheap checks match `--scope-to-change`, `tillr-gate checks --offer` exits `0` with `0` executed checks; unit tests in [`tools/tillr-gate/`](../../tools/tillr-gate/) cover `--offer` selection, mutual exclusion, empty selection, and cached tree hits, and `just pack-sync` is clean.

### Task s2: Wire pre-verify cheap checks in tillr-run offer-check and drain backstop

Implement B2 ([Section 2.2](./shortening-verify-rounds.md#22-where-cheap-checks-execute-and-why-two-seams-work-as-one), [Section 2.3](./shortening-verify-rounds.md#23-failure-paths-and-degenerate-cases), [`D-VRS1`](./shortening-verify-rounds.md#D-VRS1)): wire `tillr-run offer-check` into `land` across [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go), and [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts), and add the pre-verify `--offer --scope-to-change` drain backstop in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (placing new helpers under `tools/tillr-drain/internal/` to obey `TestArchitecture`). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s1, s5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test ./claude ./native -run 'Test.*Land|Test.*Offer' && go -C tools/tillr-drain test ./drain -run 'Test.*Workflow|Test.*Offer' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** Inside `land` ([`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), [`tools/tillr-run/native/ending.go`](../../tools/tillr-run/native/ending.go), and [`tools/tillr-run/backends/pi/land.ts`](../../tools/tillr-run/backends/pi/land.ts)), `tillr-run offer-check` runs `tillr-gate checks --offer --scope-to-change` before writing the landing offer, appends `run.offer-check` to `offer-checks.jsonl` with zero `gate.started`, `gate.verdict`, or `drain.refusal` events, and returns `fail` immediately as an in-session `tool_result` error.
  - **c2:** In [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), before advancing from a `write` node (`build`) to `verify`, `tillr-drain` runs `tillr-gate checks --offer --scope-to-change` outside `land.lock` (hitting cached `treeFingerprint` results when already passed at `land`) and routes any `fail` back to `build` with the concrete check output before `verify` is dispatched.
  - **c3:** Both seams never convict a candidate on `unknown` check outcomes (unless `base..head` modified `.tillr.toml` or check declarations and broke loading), and fast `scope: "tree"` checks already red on `base_sha` are acquitted via clean-base replay without charging the candidate; `TestArchitecture` and `just pack-sync` pass.

### Task s3: Escalate twice-refused unfixed criteria to design and retire verify-triage operator hold

Implement B5 ([Section 4.1](./shortening-verify-rounds.md#41-signal-a--criterion-refused-twice-unfixed-repeated-unfixed-criterion), [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3) Signal A): update `collectVerifyFeedback` in [`tools/tillr-drain/drain/verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go) and `appendRefusal` in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) to escalate consecutive `not-done` + `"not-fixed"` criteria automatically to `design`, and retire the `"needs you"` / operator hold on `verify-triage` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/), and [`tools/tillr-view/`](../../tools/tillr-view/). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . ./holdrules ./drain -run 'TestArchitecture|TestContract|TestEveryReasonConstantHasAHoldRule|Test.*Verify.*Repeat|Test.*Triage' && go -C tools/tillr-view test . -run 'TestWaitingEveryDrainReasonHasARule' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** At `RefusalVerifyNotDone`, `collectVerifyFeedback` ([`tools/tillr-drain/drain/verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go)) and `appendRefusal` ([`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go)) inspect the immediately preceding `verify-not-done` refusal in the current convergence epoch and trigger Signal A when either (a) any criterion is `not-done` in both consecutive verify rounds and `EarlierFindingFates` records `Fate == "not-fixed"` for that criterion (even when `verifyFindingSnapshot` changed), or (b) an identical finding text repeats on an unchanged `verifyFindingSnapshot`.
  - **c2:** When Signal A fires, the drain releases the build lane, pins the candidate, and routes the item automatically to `design` with both consecutive verdicts, the `"not-fixed"` finding fates, and the diff attached, without holding on `"the operator"` or `"needs you"`.
  - **c3:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/) (regenerated via `TILLR_CONTRACT_UPDATE=1 go -C tools/tillr-drain test . -run TestContract`), and [`tools/tillr-view/`](../../tools/tillr-view/) retire the `"needs you"` / operator hold on `verify-triage`; `TestArchitecture`, `TestContract`, `TestWaitingEveryDrainReasonHasARule`, and `just pack-sync` pass.

### Task s4: Measure S1 candidate size pre-verify and across all item kinds with escalation precedence

Implement B6 ([Section 4.2](./shortening-verify-rounds.md#42-signal-b--first-candidate-over-the-size-limit-s1--27-files-or--1200-added-lines), [Section 4.4](./shortening-verify-rounds.md#44-precedence-when-multiple-signals-fire-on-the-same-refusal), [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3) Signal B): run `MeasureCandidateSize` ([`tools/tillr-drain/internal/boundary/candidate_size.go`](../../tools/tillr-drain/internal/boundary/candidate_size.go)) at the pre-verify transition on unjudged first candidates as well as at `RefusalVerifyNotDone` and `RefusalGate`, remove the `requestWordsFor == nil` and `repeatedFinding != ""` filters in `verifierSplitCall` ([`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)), and enforce `Signal B > Signal A > Signal C` precedence on the same refusal. Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain ./internal/boundary -run 'Test.*Split|Test.*CandidateSize|Test.*Precedence|Test.*Workflow' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** At the pre-verify transition in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (for an unjudged candidate) as well as at `RefusalVerifyNotDone` and `RefusalGate`, `MeasureCandidateSize` ([`tools/tillr-drain/internal/boundary/candidate_size.go`](../../tools/tillr-drain/internal/boundary/candidate_size.go)) measures `BaseSHA..workerHead` excluding derived pack-mirror paths, and when `files > file_limit` (`27`) or `added_lines > added_line_limit` (`1200`) without a prior `S1AnsweredNoSplit` in the current convergence epoch, pins the donor, releases the lane, and routes to `design` before `verify`.
  - **c2:** `verifierSplitCall` in [`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go) applies across all item kinds (request, document-backed, and generated, with `requestWordsFor == nil` no longer returning `nil, nil`) and is not suppressed by `repeatedFinding != ""`, while never splitting a candidate already accepted by its verifier ([`D-SP4`](./tillr-item-split.md#decision-ledger)).
  - **c3:** When multiple escalation signals hold on the same refusal, one deterministic precedence rule (`Signal B > Signal A > Signal C`) selects the next seat without double-routing; `TestArchitecture` and `just pack-sync` pass.

### Task s5: Restore tillr-gate checks --offer cheap-check selector dropped by d05fee40

Restore B1 ([Section 2.1](./shortening-verify-rounds.md#21-which-checks-count-as-cheap), [Section 2.2](./shortening-verify-rounds.md#22-where-cheap-checks-execute-and-why-two-seams-work-as-one), [`D-VRS1`](./shortening-verify-rounds.md#D-VRS1)) after merge commit `d05fee40` inadvertently reverted `85cff693`: restore `--offer` in `checksFace` ([`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go)) and `isOfferCheck` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), selecting all `tier == "fast"` checks matching `--scope-to-change` with mutual exclusion against `--fast-tree`, `--heavy-tree`, and `--live` (added in `95833c6a`), and restore the `--offer` unit tests in [`tools/tillr-gate/checkscope_test.go`](../../tools/tillr-gate/checkscope_test.go). Run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test . -run 'Test.*Checks|Test.*Offer|TestClassificationScanGoSites' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr-gate checks --offer` is restored in `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go), is mutually exclusive with `--fast-tree`, `--heavy-tree`, and `--live` (exiting non-zero on any combination), and selects all checks with `tier == "fast"` matching `--scope-to-change` via `isOfferCheck` in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go) without requiring any new fields on existing manifests under [`tools/gate/checks/`](../../tools/gate/checks/).
  - **c2:** `--offer` preserves `treeFingerprint` caching for `scope: "tree"` checks under `<git-common-dir>/tillr-gate/results/` and existing `checkresult` pass/fail/unknown classification without acquiring `land.lock` or touching `.tillr/state.db`.
  - **c3:** When zero cheap checks match `--scope-to-change`, `tillr-gate checks --offer` exits `0` with `0` executed checks; unit tests in [`tools/tillr-gate/checkscope_test.go`](../../tools/tillr-gate/checkscope_test.go) cover `--offer` selection, mutual exclusion (including `--live`), empty selection, and cached tree hits, and `just pack-sync` is clean.
