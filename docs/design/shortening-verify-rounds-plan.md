---
title: "Shortening verify rounds: Implementation Plan"
status: accepted
stage: DECIDED
updated: 2026-12-25
planning-actions: none
depends-on:
  - shortening-verify-rounds.md
summary: >
  Updated 2026-12-13 against 6af375198b0b: B1 (5151a154) and the in-session
  offer-check half of B2 (b9207e3f) are built on main and graduated to
  ../reference/tillr-offer-checks.md; B3 (d90a0b77) and B4 (d24bb8f0) are built
  on main and graduated to ../reference/tillr-verifier-judgment-across-rebase.md;
  B5 (cb7ddf2e) and B6 (360f76a7) are built on main; and B7 is tracked in
  tillr-mechanic-escalation-plan.md (Task s6). Only the drain pre-verify
  backstop half of Task s2 remains unbuilt.
vantage:
  status-chip: true
---

# Shortening verify rounds: Implementation Plan

**Design:** [`shortening-verify-rounds.md`](./shortening-verify-rounds.md)
**Tree surveyed at:** `6af375198b0b` (2026-12-13); Task s2 resurveyed at `436edcff2264` (2026-12-25)

The task cuts below implement the work from [`shortening-verify-rounds.md`](./shortening-verify-rounds.md) ([`D-VRS1`](./shortening-verify-rounds.md#D-VRS1) and [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3), designer's decisions from the 2026-12-01 request; the owner may overturn any of them). Zero open questions hold `s1`–`s5`.

## Ground Truth on HEAD

- **B1 (`s1`, `s5`) and in-session B2 (`s2`) are built on `HEAD` (`6af375198b0b`):** `tillr-gate checks --offer` (`85cff693`, `7cf18b14`, `5151a154`) and in-session `tillr-run offer-check` (`b9207e3f`) are built on `main` and graduated to [`tillr-offer-checks.md`](../reference/tillr-offer-checks.md). Only the pre-verify `--offer` drain backstop in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) remains unbuilt from `s2`.
- **B3 and B4 are built on `HEAD` (`6af375198b0b`):** `RebasePreservesTree` and `InferPreUpgradeJudgedBase` (`d90a0b77`) and clean-rebase `JudgeReceipt` carry-over (`d24bb8f0`) are built and graduated to [`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md).
- **B5 (`s3`) is built on `HEAD` (`6af375198b0b`):** `cb7ddf2e` escalated consecutive `not-done` + `"not-fixed"` criteria to `design` (`ReasonVerifyRepeatedUnfixed`) and retired the `"needs you"` / operator hold on `verify-triage`.
- **B6 (`s4`) is built on `HEAD` (`6af375198b0b`):** `360f76a7` wired pre-verify and refusal-time `MeasureCandidateSize` (`S1`) split calls across all item kinds.

## Cross-plan coverage

Seven build items (`B1`–`B7`) are listed in [Section 7 of `shortening-verify-rounds.md`](./shortening-verify-rounds.md#7-build-items-that-follow). Three are already built or planned elsewhere and are intentionally excluded from `## Tasks` below so concurrent items do not collide:

- **B3 (`RebasePreservesTree` and `InferPreUpgradeJudgedBase`):** Already built on HEAD (`806bb501babf`) in [`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`](../../tools/tillr-drain/internal/joinmerge/rebase_preserves.go).
- **B4 (verifier judgment carry-over across clean loop rebases, [`D-VRS2`](./shortening-verify-rounds.md#D-VRS2)):** Built on `main` (`d24bb8f0`) and graduated to [`tillr-verifier-judgment-across-rebase.md`](../reference/tillr-verifier-judgment-across-rebase.md), covering [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go), [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), and [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go).
- **B7 (post-settlement mechanic/design router for `distinct_failing_causes` and `non_converging_refusals`, [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3) Signal C):** Already planned as [`Task s6`](./tillr-mechanic-escalation-plan.md#task-s6-wire-the-unified-escalation-chain-router-and-drainescalated-store-events) in [`tillr-mechanic-escalation-plan.md`](./tillr-mechanic-escalation-plan.md) (`After: s1, s4`, `Waits on questions: none`), covering [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) and [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go).

## Map and Traps

- **Drain architecture ceiling (`TestArchitecture`):** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Place new helpers under `tools/tillr-drain/internal/` (never add new domain `.go` files directly in `tools/tillr-drain/drain/`), keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and add zero fields or mutexes to `struct Loop`.
- **Pack mirror and formatting:** Stage new files first, run `just format`, and run `just pack-sync` in the same commit whenever `tools/tillr*` changes so `yolo-packs/tillr/` stays identical (`go -C tools/tillr run ./cmd/pack-sync-check`).
- **Hold rules and contract snapshots (`s3`):** When retiring `"needs you"` / operator holds on `verify-triage` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), regenerate [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/) snapshots (`TILLR_CONTRACT_UPDATE=1 go -C tools/tillr-drain test . -run TestContract`) and update [`tools/tillr-view`](../../tools/tillr-view/) (`TestWaitingEveryDrainReasonHasARule`) in the same commit.

## Tasks

### Task s1: Add tillr-gate checks --offer cheap-check selector

Implement B1 ([Section 2.1](./shortening-verify-rounds.md#21-which-checks-count-as-cheap), [Section 2.2](./shortening-verify-rounds.md#22-where-cheap-checks-execute-and-why-two-seams-work-as-one), [`D-VRS1`](./shortening-verify-rounds.md#D-VRS1)): add `--offer` to `checksFace` in [`tools/tillr-gate/checks.go`](../../tools/tillr-gate/checks.go) and the check-selection predicate in [`tools/tillr-gate/checkfiles.go`](../../tools/tillr-gate/checkfiles.go), selecting all `tier: "fast"` checks matching `--scope-to-change` with zero manifest schema changes (optional per-check `"offer"` overrides are settled under [`OQ-OCH1`](../reference/tillr-offer-checks.md#OQ-OCH1)). Run `just format` and `just pack-sync`.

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

Implement the unbuilt half of B2 ([Section 2.2](./shortening-verify-rounds.md#22-where-cheap-checks-execute-and-why-two-seams-work-as-one), [Section 2.3](./shortening-verify-rounds.md#23-failure-paths-and-degenerate-cases), [`D-VRS1`](./shortening-verify-rounds.md#D-VRS1), [`D-VRS4`](./shortening-verify-rounds.md#D-VRS4)): before the drain sends a candidate from its last writing step to `verify`, it runs the existing `tillr-run offer-check` command on that candidate and returns a failure to the writer. This is one commit in `tools/tillr-drain` and its pack mirror.

**Already built; do not edit `tools/tillr-run` or `tools/tillr-gate`.** The check inside the worker's `land` call landed in `b9207e3f` and is described in [`tillr-offer-checks.md`](../reference/tillr-offer-checks.md).

**The first step cannot write, by design.** `planned-build@v1` starts with a read-only `plan` step, whose worktree refuses edits. That step should write no proposal and end with `RESULT: done`; the `work` step then has write access and makes the change.

**Build it in this order:**

1. **Helper package `tools/tillr-drain/internal/preverify/`** (new). Its `doc.go` declares `// tillr-arch: layer=3 imports=gatespans`.
   - If `settings.ReadChecksDir` succeeds and both that directory and `settings.DefaultChecksDir` are missing from the worktree, answer "proceed" without starting a process.
   - Otherwise empty the scratch directory `pre-verify-checks/` under the run's record directory (`RunDir`), so a repeated settlement never reads an old record. Run `<RunBin> offer-check --cwd <worktree> --durable <that directory> --base <base> --head <head>`.
   - Build the child environment as `gatespans.ReplayChildEnv` does: `subprocenv.WorkerIsolated(...)` plus `subprocenv.SensitiveGitKeys`. This removes `TILLR_RUN_ID`, so passing `scope: "tree"` checks are saved for the landing gate, which [`OQ-ER1`](../reference/tillr-evidence-registry-and-suite-guardrail.md#OQ-ER1) reserves to loop-owned runs.
   - Classify the answer with the table below. Do not decode a `gate.verdict` envelope: `claude.RunOfferChecks` already does that, and already handles a `tillr-gate` that exits without printing one.

   | `offer-check` exit | Last line of `offer-checks.jsonl` | Answer |
   | :--- | :--- | :--- |
   | `record.ExitOK` | any or none | Proceed. This includes failures `offer-check` judged to be timeouts or machine faults. |
   | `record.ExitNegative` | `result` is `fail` | Failed: return `failed_checks` and the refusal text from standard output. |
   | `record.ExitNegative` | `result` is `unknown` | Failed only if `settings.ReadChecksDir` returns an error for the worktree or `gatespans.GateCheckDeclarationError` matches the refusal text. `offer-check` refuses an `unknown` only when `base..head` edited `.tillr.toml` or the checks directory, so together these mean the candidate broke check loading. Otherwise proceed. |
   | `record.ExitNegative` | none | Proceed and report the text: no check judged the candidate. |
   | anything else, or the process did not start | any or none | Proceed and report the error. |

2. **Process call.** Add an optional step interface beside `ReplayStep`, implemented by `ProcessSteps` in [`tools/tillr-drain/drain/steps.go`](../../tools/tillr-drain/drain/steps.go) using its `RunBin`. A step set without it skips the backstop, so existing test doubles keep working. Call it through `restartWork`, and return its error unchanged when a restart or stop interrupts it.
3. **Call site.** In `Loop.settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), call it after the `if next < 0` block and before the comment `// Preserve the full extracted report`. By then `preVerifySizeGate` and `settleBoundaryCandidate` have run. Use the guard on `preVerifySizeGate`, plus `d.BlockConflict == nil`, `l.lanePatchRef(d.LaneID) == ""` (not a fork lane) and an empty `dirty`. Choose the base as `preVerifySizeGate` does: `Loop.fenceDiffBase`, falling back to `base`.
4. **On a failure with `failed_checks`, ask whether the trunk is already red.** Call `Loop.trunkAlreadyRed` with a `GateOutcome` holding `GateFailed` and those check IDs. Proceed to `verify` when the reading is `Confirmed` or has a `RepairedAt`; the landing gate then does the usual trunk handling. Otherwise refuse, including when the replay could not judge, which is the rule the landing gate uses. Do not call `Loop.settleTrunkAlreadyRed`: it can rebase the lane, file a fixer or hold the item, and those belong to landing. The lane must still be held after the replay, because `verify` or the refusal needs it. A declaration-loading failure has no check IDs and skips this step.
5. **To refuse, follow the `checkloop.OutcomeFindings` case in `Loop.settleStageCheckLoop`:** `nodeOutcome("refused")`, a `Candidate` whose `WorkerSession` comes from `Loop.checkLoopWriterSession` with no batches, `Loop.refuse` with `RefusalVerifyNotDone`, `abandon`, then `markExamined`. Set `FailingChecks` and `RefusalDetail`, and leave `VerifyFeedback` nil. With no verifier feedback, the refusal does not count toward the verifier-attempt split limit (`substantiveVerifierRefusals`) or the repeated-criterion signal (`collectVerifyFeedbackAndSignalA`).
6. **Tests, in the same commit.** Name every one `TestPreVerify...` so the command below selects it. Cover each row of the table, the missing-directory skip, `TILLR_RUN_ID` absent from the child environment, and a stale record ignored. In `drain/`, cover: a failure returns to the writer with no `verify` run started; a pass reaches `verify`; a check red on the base reaches `verify` with the lane still held; an unjudged replay refuses; and the refusal advances neither counter in step 5. Then run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s1, s5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 120s ./internal/preverify ./drain -run '^TestPreVerify' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/preverify/` runs `tillr-run offer-check` on the candidate with `TILLR_RUN_ID` removed from its environment and an emptied scratch directory, skips when no checks directory exists, and classifies the exit code and `offer-checks.jsonl` record as the task's table states. `tools/tillr-run` and `tools/tillr-gate` are unchanged.
  - **c2:** In `Loop.settleNodeFormat` ([`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)), a candidate leaving the last writing step before `verify` is checked outside `land.lock`. A failure not already red on the base returns it to that writer with the failing check IDs, commands and output, before any `verify` run starts. The refusal is `RefusalVerifyNotDone` with no `VerifyFeedback`, so it advances neither the verifier-attempt split count nor the repeated-criterion signal.
  - **c3:** The backstop never refuses a candidate on an `unknown` result, a missing record or a process error, except when `base..head` edited `.tillr.toml` or the checks directory and the check declarations no longer load. Checks already red on the base are acquitted through `Loop.trunkAlreadyRed` with the lane still held, and a replay that cannot judge does not acquit. The `TestPreVerify` tests, `TestArchitecture` and the pack-sync check pass.

### Task s3: Escalate twice-refused unfixed criteria to design and retire verify-triage operator hold

Implement B5 ([Section 4.1](./shortening-verify-rounds.md#41-signal-a---criterion-refused-twice-unfixed-repeated-unfixed-criterion), [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3) Signal A): update `collectVerifyFeedback` in [`tools/tillr-drain/drain/verify_triage.go`](../../tools/tillr-drain/drain/verify_triage.go) and `appendRefusal` in [`tools/tillr-drain/drain/events.go`](../../tools/tillr-drain/drain/events.go) to escalate consecutive `not-done` + `"not-fixed"` criteria automatically to `design`, and retire the `"needs you"` / operator hold on `verify-triage` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/contract/`](../../tools/tillr-drain/contract/), and [`tools/tillr-view/`](../../tools/tillr-view/). Run `just format` and `just pack-sync`.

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

Implement B6 ([Section 4.2](./shortening-verify-rounds.md#42-signal-b---first-candidate-over-the-size-limit-s1--27-files-or--1200-added-lines), [Section 4.4](./shortening-verify-rounds.md#44-precedence-when-multiple-signals-fire-on-the-same-refusal), [`D-VRS3`](./shortening-verify-rounds.md#D-VRS3) Signal B): run `MeasureCandidateSize` ([`tools/tillr-drain/internal/boundary/candidate_size.go`](../../tools/tillr-drain/internal/boundary/candidate_size.go)) at the pre-verify transition on unjudged first candidates as well as at `RefusalVerifyNotDone` and `RefusalGate`, remove the `requestWordsFor == nil` and `repeatedFinding != ""` filters in `verifierSplitCall` ([`tools/tillr-drain/drain/split.go`](../../tools/tillr-drain/drain/split.go)), and enforce `Signal B > Signal A > Signal C` precedence on the same refusal. Run `just format` and `just pack-sync`.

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
