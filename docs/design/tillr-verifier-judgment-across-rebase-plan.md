---
title: "Verifier Judgment Across a Clean Loop Rebase: Implementation Plan"
status: accepted
stage: DECIDED
updated: 2026-11-30
planning-actions: none
depends-on:
  - tillr-verifier-judgment-across-rebase.md
summary: >
  Surveyed at commit 423d007a6c19: decomposes verifier-judgment carry-over
  across clean loop rebases (D-VJR1, D-VJR2) into two single-commit build tasks
  — worktree-free merge-tree rebase equivalence in tools/tillr-drain/internal/joinmerge
  (s1) and JudgeReceipt carry-over plus pre-landing and landing-record binding
  checks in tools/tillr-drain/drain (s2) — with zero open questions holding
  either task.
---

# Verifier Judgment Across a Clean Loop Rebase: Implementation Plan

**Design:** [`tillr-verifier-judgment-across-rebase.md`](./tillr-verifier-judgment-across-rebase.md)
**Design stamped at:** `0367bf406e0b21750e7227f9b8ea2eb5a0f5ce7c`
**Tree surveyed at:** `423d007a6c19` (2026-11-30)

The task cuts, internal package placement, and migration details below implement [`tillr-verifier-judgment-across-rebase.md`](./tillr-verifier-judgment-across-rebase.md) ([`D-VJR1`](./tillr-verifier-judgment-across-rebase.md#D-VJR1) and [`D-VJR2`](./tillr-verifier-judgment-across-rebase.md#D-VJR2), designer's decisions from an operator request of 2026-11-30); the owner may overturn any of them, and zero open questions hold these tasks.

## Ground Truth on HEAD

- **Current re-judgment behavior (`423d007a6c19`):** `Loop.preRebaseRepairedTrunk` in [`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go) and `Loop.repairMirrorOnlyConflict` in [`tools/tillr-drain/drain/conflict.go`](../../tools/tillr-drain/drain/conflict.go) set `candidate.RebasedFromHead = oldHead` when `candidate.RebasedFromHead == ""`. `Loop.judgeCandidate` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) then checks `receipt != nil && c.RebasedFromHead != "" && receipt.Options.ItemID == c.ItemID && receipt.Options.Head == c.RebasedFromHead && receipt.Options.Head != workerHead`, discards `receipt`, and launches a `-fresh` verifier run via `nextUnusedJudgeRunID`.
- **Current exact-SHA guards (`423d007a6c19`):** `bindSavedJudge` and `Loop.recordLandedJudge` in [`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go) and `Loop.checkJudgeForLanding` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) require `receipt.Options.Head == workerHead` and `receipt.Options.Tree == workerTree`, while `item.CheckJudge` in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) requires `output.EvaluatedHead == o.Head` and `output.EvaluatedTree == o.Tree`.
- **Existing `joinmerge` and `boundary` helpers:** [`tools/tillr-drain/internal/joinmerge/replay.go`](../../tools/tillr-drain/internal/joinmerge/replay.go) already invokes `git merge-tree --write-tree` and `boundary.FilterMirrorConflicts` ([`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go)) inside a dedicated `internal/joinmerge` package with a valid `// tillr-arch:` header in [`tools/tillr-drain/internal/joinmerge/doc.go`](../../tools/tillr-drain/internal/joinmerge/doc.go). `rg -n 'JudgedBase|judged_base|RebasePreservesTree|InferPreUpgradeJudgedBase' tools/` returns nothing at `423d007a6c19`.

## Map and Traps

- **Drain architecture ceiling (`TestArchitecture`):** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Place new Git tree-equivalence helpers in [`tools/tillr-drain/internal/joinmerge/`](../../tools/tillr-drain/internal/joinmerge/), add zero new domain `.go` files directly in `tools/tillr-drain/drain/`, keep `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, and add zero fields or mutexes to `struct Loop`.
- **Pack mirror and formatting:** Stage new files first, run `just format`, and run `just pack-sync` in the same commit so `yolo-packs/tillr/files/local/share/tillr/` stays identical (`go -C tools/tillr run ./cmd/pack-sync-check`).
- **Keep `Options.Head` and `Options.Tree` immutable (`s2`):** Never overwrite `receipt.Options.Head` (`H_0`), `receipt.Options.Tree` (`T_0`), or `receipt.Raw` when carrying a receipt over; `item.CheckJudge` and `item.RecordJudge` must continue to validate and persist `evaluated_head == H_0` and `evaluated_tree == T_0` alongside `landed: [trunk_after]`.
- **Keep `Candidate.RebasedFromHead` across carry-over (`s2`):** Clear `c.RebasedFromHead = ""` in `Loop.judgeCandidate` only when a fresh judge actually ran on `workerHead` (`receipt.Options.Head == workerHead`); when carrying over a receipt for `H_0`, retain `c.RebasedFromHead = H_0` so subsequent rebases (`H_1 -> H_2`), `Loop.checkJudgeForLanding`, and `Loop.recordLandedJudge` (including `recoverJudgePublication` when `c.Worktree` is gone, using `l.cfg.Root`) still see `c.RebasedFromHead == receipt.Options.Head`.
- **Existing tests in [`tools/tillr-drain/drain/trunk_repair_test.go`](../../tools/tillr-drain/drain/trunk_repair_test.go) (`s2`):** Update `TestPreRebaseRepairedTrunkRejudgesWorkflowCandidateBeforeGate` to assert judgment carry-over (`[]string{"worker", "worker", "judge", "gate", "landing"}`), and update `TestPreRebaseRejudgmentFailReturnsToBuilder` and `TestPreRebaseRejudgmentAdvancesPastEndedFreshRunID` so their pre-rebase receipt is unfinished (`Raw: nil`, representing a judge interrupted before writing `eval.output`) while adding explicit tests for completed-receipt carry-over across single and chained rebases and tampered-head rejection.

## Tasks

### Task s1: Add worktree-free rebase-tree equivalence verification in internal/joinmerge

Add `RebasePreservesTree` and `InferPreUpgradeJudgedBase` in [`tools/tillr-drain/internal/joinmerge/`](../../tools/tillr-drain/internal/joinmerge/) with unit tests covering single-commit, multi-commit, same-file changed-patch-id, chained-rebase, pack-mirror-only, tampered-tree, and pre-upgrade receipt cases ([Section 2.2](./tillr-verifier-judgment-across-rebase.md#22-question-2-the-recorded-binding-and-check-sites-d-vjr2), [Section 3](./tillr-verifier-judgment-across-rebase.md#3-degenerate-cases-failure-modes-concurrency-and-pre-upgrade-state), [`D-VJR2`](./tillr-verifier-judgment-across-rebase.md#D-VJR2)). Keep `TestArchitecture` green, format Go code with `just format`, and sync the pack mirror with `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./internal/joinmerge -run 'TestRebasePreservesTree|TestInferPreUpgradeJudgedBase' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `RebasePreservesTree(ctx, repo, judgedBase, judgedHead, targetBase, candidateHead)` operates purely on Git objects in `repo` without mutating any worktree or index, requires `judgedBase` ancestor of `judgedHead`, `judgedBase` ancestor of `targetBase`, and `targetBase` ancestor of `candidateHead`, and returns `true` for identical `(judgedBase, judgedHead) == (targetBase, candidateHead)`, clean single-commit rebases (both disjoint files and same-file disjoint hunks where `git patch-id` changes), chained rebases (`B_0 -> B_1 -> B_2`), and multi-commit `judgedBase..judgedHead` rebases (including file rename in commit 1 followed by edits in commit 2).
  - **c2:** `RebasePreservesTree` returns `true` when `candidateHead^{tree}` differs from the three-way merged tree solely on `boundary.PackMirrorModule` paths whose blobs match `targetBase^{tree}` (or when `merge-tree` reports conflicts restricted to `PackMirrorModule` paths and all non-mirror paths match), and returns `false` whenever any non-mirror path is added, modified, or dropped relative to the conflict-free merge, when `targetBase` is not a descendant of `judgedBase`, when `judgedHead` is unrelated or missing, or when non-mirror hunks conflict.
  - **c3:** `InferPreUpgradeJudgedBase(ctx, repo, judgedHead, targetBase)` returns `(mergeBase, true, nil)` via `git merge-base <judgedHead> <targetBase>` when `judgedHead` exists and branched off an ancestor of `targetBase` (`mergeBase != judgedHead`), returns `("", false, nil)` without error when `judgedHead` is missing from `repo`, and passes `TestArchitecture`, `just format --check`, and `pack-sync-check`.

### Task s2: Carry passing JudgeReceipts across clean loop rebases and enforce binding at gate and land

Record `JudgedBase` and Git ref pins on `JudgeReceipt` and pre-gate rebases, carry completed passing `JudgeReceipt`s over in `Loop.judgeCandidate` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)) without launching `-fresh` verifier runs, and enforce `joinmerge.RebasePreservesTree` in `Loop.checkJudgeForLanding` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)) and `bindSavedJudge` / `Loop.recordLandedJudge` ([`tools/tillr-drain/drain/judge.go`](../../tools/tillr-drain/drain/judge.go)) ([Section 2.1](./tillr-verifier-judgment-across-rebase.md#21-question-1-which-evidence-runs-again-after-a-clean-loop-rebase-d-vjr1), [Section 2.2](./tillr-verifier-judgment-across-rebase.md#22-question-2-the-recorded-binding-and-check-sites-d-vjr2), [Section 3](./tillr-verifier-judgment-across-rebase.md#3-degenerate-cases-failure-modes-concurrency-and-pre-upgrade-state), [`D-VJR1`](./tillr-verifier-judgment-across-rebase.md#D-VJR1), [`D-VJR2`](./tillr-verifier-judgment-across-rebase.md#D-VJR2)). Add zero new domain `.go` files in `drain/` and zero fields or mutexes to `struct Loop` (`TestArchitecture`), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TestPreRebase|TestMirrorOnly|TestCheckJudgeForLanding|TestRecordLandedJudge' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr run ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `JudgeReceipt` adds `JudgedBase string` (`json:"judged_base,omitempty"`) populated from `c.BaseSHA` when judged, `Loop.judgeCandidate` pins `H_0` at `refs/tillr/runs/<judge_run_id>` via `writeRunPin` when saving a passing receipt, and `Loop.preRebaseRepairedTrunk` ([`tools/tillr-drain/drain/trunk_repair.go`](../../tools/tillr-drain/drain/trunk_repair.go)) pins pre-rebase `candidate.HeadSHA` at `refs/tillr/runs/<run_id>` before `git rebase --onto` while preserving an already-set `candidate.RebasedFromHead` across chained rebases.
  - **c2:** In `Loop.judgeCandidate`, a saved receipt with `len(receipt.Raw) > 0`, `c.RebasedFromHead == receipt.Options.Head`, and `joinmerge.RebasePreservesTree == true` (using `receipt.JudgedBase`, or `InferPreUpgradeJudgedBase` when `receipt.JudgedBase == ""`) passes `bindSavedJudge`, `item.CheckJudge` (with immutable `Options.Head = H_0` and `Options.Tree = T_0`), and `checkJudgeScope`, keeps `c.RebasedFromHead = H_0`, logs `loop: carrying verifier judgment for <item> (<judge_run>) across rebase onto <base> (judged at <head>)`, and advances without starting a `-fresh` judge run; `len(receipt.Raw) == 0` (or an unpinned pre-upgrade receipt with `JudgedBase == ""`) dispatches an unused `-fresh` run, and `CriterionHash` / `EvaluatorBinding` / `AmendmentID` mismatches are still refused by `item.CheckJudge`.
  - **c3:** `Loop.checkJudgeForLanding`, `bindSavedJudge`, and `Loop.recordLandedJudge` (including `recoverJudgePublication` when `c.Worktree` no longer exists, resolving objects via `l.cfg.Root`) accept a carried-over receipt iff `joinmerge.RebasePreservesTree` holds — writing `item.verdict` with `evaluated_head == H_0`, `evaluated_tree == T_0`, and `landed == [trunk_after]` — and reject any candidate head whose non-mirror tree differs from the conflict-free merge onto `c.BaseSHA` with `evaluator-candidate` (`ReasonJudgeUnreadable`).
  - **c4:** [`tools/tillr-drain/drain/trunk_repair_test.go`](../../tools/tillr-drain/drain/trunk_repair_test.go) updates `TestPreRebaseRepairedTrunkRejudgesWorkflowCandidateBeforeGate` to assert `[]string{"worker", "worker", "judge", "gate", "landing"}` (zero re-judgment on clean rebase) and updates `TestPreRebaseRejudgmentFailReturnsToBuilder` and `TestPreRebaseRejudgmentAdvancesPastEndedFreshRunID` to exercise `-fresh` on unfinished (`Raw: nil`) receipts, adds tests covering chained multi-repair rebases (`H_0 -> H_1 -> H_2`), same-file disjoint-hunk rebases, `repairMirrorOnlyConflict` carry-over, and tampered-head landing rejection, and passes `TestArchitecture`, `just format --check`, and `pack-sync-check`.
